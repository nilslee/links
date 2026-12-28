// links: a small list of short links, stored in Postgres.
//
// Settings (environment variables):
//
//	DATABASE_URL     Postgres connection URI (required)
//	ADMIN_TOKEN      token for adding and deleting links (empty = read only)
//	PUBLIC_BASE_URL  base URL shown in front of each slug (default: none)
//	LOG_LEVEL        debug, info, warn or error (default info)
//	PORT             listen port (default 8080)
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: parseLevel(os.Getenv("LOG_LEVEL"))}))
	if err := run(log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func parseLevel(s string) slog.Level {
	var l slog.Level
	if err := l.UnmarshalText([]byte(strings.ToUpper(s))); err != nil {
		return slog.LevelInfo
	}
	return l
}

func run(log *slog.Logger) error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is not set")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	token := os.Getenv("ADMIN_TOKEN")
	if token == "" {
		log.Warn("ADMIN_TOKEN is empty: links are read only")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return errors.New("DATABASE_URL is not a valid Postgres URI")
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	ready := &atomic.Bool{}
	srv := &server{
		store:      pgStore{pool: pool},
		adminToken: token,
		baseURL:    strings.TrimRight(os.Getenv("PUBLIC_BASE_URL"), "/"),
		ready:      ready,
		log:        log,
	}
	httpSrv := &http.Server{
		Addr:              ":" + port,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Serve at once, so the liveness probe passes while the database starts. Readiness
	// waits for the migrations.
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "port", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	go migrateUntilDone(ctx, pool, ready, log)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutCtx)
}

// migrateUntilDone retries the migrations with a backoff until they succeed. On a new
// environment the database comes up some time after the pod.
func migrateUntilDone(ctx context.Context, pool *pgxpool.Pool, ready *atomic.Bool, log *slog.Logger) {
	wait := time.Second
	for {
		err := migrate(ctx, pool, log)
		if err == nil {
			ready.Store(true)
			log.Info("migrations done, ready")
			return
		}
		log.Warn("migrations failed, will retry", "err", err, "in", wait.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if wait < 30*time.Second {
			wait *= 2
		}
	}
}
