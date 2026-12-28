package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type memStore struct {
	mu    sync.Mutex
	links map[string]Link
	down  bool
}

func (m *memStore) List(context.Context) ([]Link, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return nil, errors.New("down")
	}
	var out []Link
	for _, l := range m.links {
		out = append(out, l)
	}
	return out, nil
}

func (m *memStore) Get(_ context.Context, slug string) (Link, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.links[slug]
	if !ok {
		return Link{}, errNotFound
	}
	return l, nil
}

func (m *memStore) Add(_ context.Context, l Link) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.links[l.Slug]; ok {
		return errExists
	}
	m.links[l.Slug] = l
	return nil
}

func (m *memStore) Delete(_ context.Context, slug string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.links[slug]; !ok {
		return errNotFound
	}
	delete(m.links, slug)
	return nil
}

func (m *memStore) Ping(context.Context) error {
	if m.down {
		return errors.New("down")
	}
	return nil
}

func newTestServer(token string) (*server, *memStore) {
	st := &memStore{links: map[string]Link{}}
	ready := &atomic.Bool{}
	ready.Store(true)
	return &server{store: st, adminToken: token, baseURL: "http://links.invalid", ready: ready,
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}, st
}

func do(h http.Handler, method, path string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAddRedirectDelete(t *testing.T) {
	s, st := newTestServer("secret")
	h := s.routes()

	rec := do(h, "POST", "/links", url.Values{"slug": {"Docs"}, "url": {"https://example.com/docs"}, "token": {"secret"}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("add: got %d, want 303", rec.Code)
	}
	if _, ok := st.links["docs"]; !ok {
		t.Fatal("add: slug was not stored in lower case")
	}

	rec = do(h, "GET", "/docs", nil, nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://example.com/docs" {
		t.Fatalf("redirect: got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = do(h, "GET", "/", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "http://links.invalid/docs") {
		t.Fatalf("index: got %d, body without the link", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "1 short links.") {
		t.Fatal("index: no link count")
	}

	rec = do(h, "POST", "/links", url.Values{"slug": {"docs"}, "url": {"https://example.com/"}, "token": {"secret"}}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate: got %d, want 409", rec.Code)
	}

	rec = do(h, "POST", "/links/docs/delete", url.Values{}, map[string]string{"Authorization": "Bearer secret"})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: got %d, want 303", rec.Code)
	}
	if rec := do(h, "GET", "/docs", nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("after delete: got %d, want 404", rec.Code)
	}
}

func TestAuth(t *testing.T) {
	for _, tc := range []struct {
		name, configured, given string
		want                    int
	}{
		{"wrong token", "secret", "nope", http.StatusUnauthorized},
		{"no token given", "secret", "", http.StatusUnauthorized},
		{"no token configured", "", "", http.StatusUnauthorized},
		{"right token", "secret", "secret", http.StatusSeeOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestServer(tc.configured)
			rec := do(s.routes(), "POST", "/links", url.Values{"slug": {"a"}, "url": {"https://example.com"}, "token": {tc.given}}, nil)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestValidation(t *testing.T) {
	s, _ := newTestServer("secret")
	h := s.routes()
	for _, tc := range []struct{ slug, url string }{
		{"healthz", "https://example.com"},
		{"-bad", "https://example.com"},
		{"has space", "https://example.com"},
		{strings.Repeat("a", 64), "https://example.com"},
		{"ok", "javascript:alert(1)"},
		{"ok", "ftp://example.com"},
		{"ok", "https://"},
		{"ok", "https://example.com/" + strings.Repeat("a", 2048)},
	} {
		rec := do(h, "POST", "/links", url.Values{"slug": {tc.slug}, "url": {tc.url}, "token": {"secret"}}, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("slug %.20q url %.30q: got %d, want 400", tc.slug, tc.url, rec.Code)
		}
	}
}

func TestProbes(t *testing.T) {
	s, st := newTestServer("secret")
	h := s.routes()
	if rec := do(h, "GET", "/readyz", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("readyz: got %d", rec.Code)
	}
	st.down = true
	if rec := do(h, "GET", "/readyz", nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with the database down: got %d", rec.Code)
	}
	if rec := do(h, "GET", "/healthz", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("healthz must not depend on the database: got %d", rec.Code)
	}
	st.down = false
	s.ready.Store(false)
	if rec := do(h, "GET", "/readyz", nil, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz before migrations: got %d", rec.Code)
	}
}

func TestMigrationsLoad(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 || ms[0].version != 1 {
		t.Fatalf("want migrations starting at 1, got %+v", ms)
	}
	for i := 1; i < len(ms); i++ {
		if ms[i].version <= ms[i-1].version {
			t.Fatalf("migrations out of order: %d after %d", ms[i].version, ms[i-1].version)
		}
	}
}
