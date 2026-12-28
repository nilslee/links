package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

//go:embed web/index.html
var webFiles embed.FS

var indexTmpl = template.Must(template.ParseFS(webFiles, "web/index.html"))

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// reserved are paths of the app itself, so they cannot be slugs.
var reserved = map[string]bool{"healthz": true, "readyz": true, "links": true, "api": true, "favicon.ico": true}

type server struct {
	store      Store
	adminToken string
	baseURL    string
	ready      *atomic.Bool
	log        *slog.Logger
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /api/links", s.apiList)
	mux.HandleFunc("POST /links", s.add)
	mux.HandleFunc("POST /links/{slug}/delete", s.del)
	mux.HandleFunc("GET /{slug}", s.redirect)
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
		h.ServeHTTP(w, r)
	})
}

// healthz is the liveness probe: the process serves HTTP. It does not touch the database,
// so a database outage does not restart the pods.
func (s *server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte("ok\n"))
}

// readyz is the readiness probe: migrations are done and the database answers.
func (s *server) readyz(w http.ResponseWriter, r *http.Request) {
	if !s.ready.Load() {
		http.Error(w, "migrations not done", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte("ready\n"))
}

type indexData struct {
	Links   []Link
	BaseURL string
	Message string
	Error   string
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, indexData{Message: r.URL.Query().Get("msg")})
}

func (s *server) render(w http.ResponseWriter, r *http.Request, code int, d indexData) {
	links, err := s.store.List(r.Context())
	if err != nil {
		s.log.Error("list links", "err", err)
		http.Error(w, "database error", http.StatusServiceUnavailable)
		return
	}
	d.Links, d.BaseURL = links, s.baseURL
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	if err := indexTmpl.Execute(w, d); err != nil {
		s.log.Error("render index", "err", err)
	}
}

func (s *server) apiList(w http.ResponseWriter, r *http.Request) {
	links, err := s.store.List(r.Context())
	if err != nil {
		s.log.Error("list links", "err", err)
		http.Error(w, "database error", http.StatusServiceUnavailable)
		return
	}
	if links == nil {
		links = []Link{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(links)
}

// authorized accepts the admin token from the form field "token" or from
// "Authorization: Bearer <token>". With no token configured, every write is refused.
func (s *server) authorized(r *http.Request) bool {
	if s.adminToken == "" {
		return false
	}
	got := r.PostFormValue("token")
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		got = strings.TrimPrefix(h, "Bearer ")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.adminToken)) == 1
}

func validURL(raw string) bool {
	if len(raw) > 2048 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func validSlug(slug string) bool { return slugRe.MatchString(slug) && !reserved[slug] }

func (s *server) add(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if !s.authorized(r) {
		s.render(w, r, http.StatusUnauthorized, indexData{Error: "wrong admin token"})
		return
	}
	l := Link{
		Slug: strings.ToLower(strings.TrimSpace(r.PostFormValue("slug"))),
		URL:  strings.TrimSpace(r.PostFormValue("url")),
		Note: strings.TrimSpace(r.PostFormValue("note")),
	}
	switch {
	case !validSlug(l.Slug):
		s.render(w, r, http.StatusBadRequest, indexData{Error: "slug: 1 to 63 of a-z, 0-9 and -, not a reserved name"})
		return
	case !validURL(l.URL):
		s.render(w, r, http.StatusBadRequest, indexData{Error: "url: an http or https URL of 2048 characters or fewer"})
		return
	case len(l.Note) > 200:
		s.render(w, r, http.StatusBadRequest, indexData{Error: "note: 200 characters or fewer"})
		return
	}
	if err := s.store.Add(r.Context(), l); err != nil {
		if errors.Is(err, errExists) {
			s.render(w, r, http.StatusConflict, indexData{Error: "slug " + l.Slug + " already exists"})
			return
		}
		s.log.Error("add link", "err", err)
		http.Error(w, "database error", http.StatusServiceUnavailable)
		return
	}
	s.log.Info("added link", "slug", l.Slug)
	http.Redirect(w, r, "/?msg="+url.QueryEscape("added "+l.Slug), http.StatusSeeOther)
}

func (s *server) del(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if !s.authorized(r) {
		s.render(w, r, http.StatusUnauthorized, indexData{Error: "wrong admin token"})
		return
	}
	slug := r.PathValue("slug")
	if err := s.store.Delete(r.Context(), slug); err != nil {
		if errors.Is(err, errNotFound) {
			s.render(w, r, http.StatusNotFound, indexData{Error: "no link " + slug})
			return
		}
		s.log.Error("delete link", "err", err)
		http.Error(w, "database error", http.StatusServiceUnavailable)
		return
	}
	s.log.Info("deleted link", "slug", slug)
	http.Redirect(w, r, "/?msg="+url.QueryEscape("deleted "+slug), http.StatusSeeOther)
}

func (s *server) redirect(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if !validSlug(slug) {
		http.NotFound(w, r)
		return
	}
	l, err := s.store.Get(r.Context(), slug)
	if errors.Is(err, errNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Error("get link", "err", err)
		http.Error(w, "database error", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, l.URL, http.StatusFound)
}
