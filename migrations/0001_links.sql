-- 0001: the links table. Migrations must stay backward compatible (expand, migrate,
-- contract), because the previous version runs against the new schema during a rollout.
CREATE TABLE links (
    slug       text PRIMARY KEY CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    url        text NOT NULL CHECK (length(url) <= 2048),
    note       text NOT NULL DEFAULT '' CHECK (length(note) <= 200),
    created_at timestamptz NOT NULL DEFAULT now()
);
