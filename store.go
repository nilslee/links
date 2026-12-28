package main

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Link is one short link.
type Link struct {
	Slug      string    `json:"slug"`
	URL       string    `json:"url"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
}

var (
	errNotFound = errors.New("not found")
	errExists   = errors.New("slug already exists")
)

// Store is what the handlers need from the database.
type Store interface {
	List(ctx context.Context) ([]Link, error)
	Get(ctx context.Context, slug string) (Link, error)
	Add(ctx context.Context, l Link) error
	Delete(ctx context.Context, slug string) error
	Ping(ctx context.Context) error
}

type pgStore struct{ pool *pgxpool.Pool }

func (s pgStore) List(ctx context.Context) ([]Link, error) {
	rows, err := s.pool.Query(ctx, "SELECT slug, url, note, created_at FROM links ORDER BY created_at DESC, slug")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Link, error) {
		var l Link
		err := r.Scan(&l.Slug, &l.URL, &l.Note, &l.CreatedAt)
		return l, err
	})
}

func (s pgStore) Get(ctx context.Context, slug string) (Link, error) {
	var l Link
	err := s.pool.QueryRow(ctx, "SELECT slug, url, note, created_at FROM links WHERE slug = $1", slug).
		Scan(&l.Slug, &l.URL, &l.Note, &l.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Link{}, errNotFound
	}
	return l, err
}

func (s pgStore) Add(ctx context.Context, l Link) error {
	_, err := s.pool.Exec(ctx, "INSERT INTO links (slug, url, note) VALUES ($1, $2, $3)", l.Slug, l.URL, l.Note)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return errExists
	}
	return err
}

func (s pgStore) Delete(ctx context.Context, slug string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM links WHERE slug = $1", slug)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	return nil
}

func (s pgStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
