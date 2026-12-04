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
Run again, it starts or reuses the same `dispatch-pg` container, which runs its pinned image:
pgvector on PostgreSQL 18, whose `vector` extension the migrations need.
The migrations also need `btree_gin`, a contrib extension that PostgreSQL includes.
A migration creates each of the two extensions.
The script refuses a `dispatch-pg` on any other image or major and prints the commands that dump that container's databases and restore them into a new container on the pinned image.
The database retains the migrated schema; tests only truncate rows they create.

