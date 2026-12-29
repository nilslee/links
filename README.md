# links

A small list of short links for the homelab. Open `/<slug>` to follow a link. The page at
`/` lists the links and has forms to add and delete them with an admin token.

It is also the first real app on the homelab app deployment path: a Go web app with one
Postgres database and one secret.

## What it needs

`score.yaml` says what the app is and needs. Nothing in it depends on the environment.

| Score resource | Platform object | Gives the app |
|---|---|---|
| `db` (postgres) | `PostgresInstance links-db` | `DATABASE_URL` |
| `admin` (secret) | `AppSecret links-admin` | `ADMIN_TOKEN` |
| `route` (route) | `HTTPRoute links-route` | the HTTP route, host `links.invalid` here |

The deploy repo sets the real hostnames, `PUBLIC_BASE_URL`, the replicas and the database
plan for each environment. The secret store holds the admin token.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `DATABASE_URL` | (required) | Postgres connection URI |
| `ADMIN_TOKEN` | empty | Token for adding and deleting links. Empty means read only |
| `PUBLIC_BASE_URL` | empty | Base URL shown in front of each slug |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `PORT` | `8080` | Listen port |

## Endpoints

| Path | What it does |
|---|---|
| `GET /` | The list and the forms |
| `GET /<slug>` | `302` to the URL of the slug |
| `GET /api/links` | The links as JSON |
| `POST /links` | Add a link: form fields `slug`, `url`, `note`, `token` |
| `POST /links/<slug>/delete` | Delete a link: form field `token`, or `Authorization: Bearer <token>` |
| `GET /healthz` | Liveness: the process serves HTTP. It does not check the database |
| `GET /readyz` | Readiness: the migrations are done and the database answers |

## Database migrations

The app runs its migrations itself when it starts:

- The SQL files are in `migrations/`, named `NNNN_name.sql`, and embedded in the binary.
- Before it migrates, the app takes the Postgres advisory lock **`465625312115`** (the
  bytes of `links` as a big-endian integer). Two replicas never migrate at the same time.
  Do not change this key.
- Each migration runs in its own transaction and adds its row to `schema_migrations`.
- The HTTP server starts at once. `/readyz` fails until the migrations are done, and the
  app retries them with a backoff while the database starts.

Every migration must be **backward compatible**, because the old version runs against the
new schema during a rollout and after a rollback:

1. **Expand:** add the new table, column or index. A new column is nullable or has a default.
2. **Migrate:** release code that writes both forms, then backfill.
3. **Contract:** in a later release, when no running version uses the old form, drop it.

Never rename or drop a column in the same release that stops using it.

## Develop

```bash
go test ./...
docker run -d --name links-pg -e POSTGRES_USER=app -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=app -p 127.0.0.1:5432:5432 postgres:17-alpine
DATABASE_URL=postgresql://app:pw@127.0.0.1:5432/app ADMIN_TOKEN=dev go run .
```

## CI

- `.github/workflows/release.yaml` releases each merge to `main`: build, CVE scan, push and
  the staging version.
- `.github/workflows/pr.yaml` checks each PR: build without a push, render and schema check.
- The Docker build runs `gofmt`, `go vet` and `go test`.

The release and PR logic is not in this repo. Both callers check out the signed branch of
the platform repo, verify its signature and run the shared actions from it.

This repo is public. It must not name internal hosts, addresses or secret store paths. CI
checks this on every run.

Final check of the app deployment build: release test on 29 Dec 2026.
