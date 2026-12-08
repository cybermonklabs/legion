---
title: Local Postgres
---
## Local Postgres

Start the local database once:

```sh
cd packages/envoy
./scripts/dev-postgres.sh
```

It prints the `DATABASE_URL` to use for development and tests.
Run again, it reuses the same `dispatch-pg` container, starting it if it is stopped.
The container runs its pinned image, pgvector on PostgreSQL 18 with `pg_textsearch` 1.5.1; the migrations need its `vector` extension.
The script creates it with `pg_stat_statements` and `pg_textsearch` preloaded; the priorities read's bound test reads statement database time from `pg_stat_statements`.
The migrations also need `btree_gin`, a contrib extension that PostgreSQL includes.
A migration creates each of the two extensions.
The script refuses a `dispatch-pg` on any other image, and one on the pinned image whose server does not preload both `pg_stat_statements` and `pg_textsearch`, and prints the commands that dump that container's databases and restore them into a new container on the pinned image.
The database retains the migrated schema; tests only truncate rows they create.

