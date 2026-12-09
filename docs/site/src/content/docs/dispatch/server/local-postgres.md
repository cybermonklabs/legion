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
The script preloads `pg_stat_statements` and `pg_textsearch` with `-c shared_preload_libraries=pg_stat_statements,pg_textsearch`, replacing the image's own preload argument.
The priorities read's bound test, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, reads each statement's database time from `pg_stat_statements` and stops where that module is not preloaded.
The migrations also need `btree_gin`, a contrib extension that PostgreSQL includes.
A migration creates each of the two extensions.
The script refuses a `dispatch-pg` on any other image, and one on the pinned image whose server's `shared_preload_libraries` lacks either library, including a container created before the script passed the argument.
It prints the move-aside commands that dump that container's databases and restore them into a new container on the pinned image with both libraries preloaded.
The database retains the migrated schema; tests only truncate rows they create.

