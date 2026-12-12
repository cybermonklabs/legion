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
The container runs its pinned image, pgvector on PostgreSQL 18 with `pg_textsearch` 1.5.1; the migrations need its `vector` and `pg_textsearch` extensions.
The script preloads `pg_stat_statements` and `pg_textsearch` with `-c shared_preload_libraries=pg_stat_statements,pg_textsearch`, replacing the image's own preload argument, and turns `pg_textsearch`'s segment compression off with `-c pg_textsearch.compress_segments=off`, as production's Cloud SQL flag of that name does: `pg_textsearch` 1.5.1 cannot read a compressed posting block near a segment's end.
The priorities read's bound test, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, reads each statement's database time from `pg_stat_statements` and stops where that module is not preloaded.
The migrations also need `btree_gin`, a contrib extension that PostgreSQL includes.
A migration creates each of the three extensions.
`pg_textsearch` provides the BM25 index access method that a search of the present ranks its keyword half by.
A server that does not load it in `shared_preload_libraries` fails that migration, and the boot says so (`explainMigrateError`).
On Cloud SQL, the database flag `cloudsql.enable_pg_textsearch` loads it, which restarts the instance.
The script refuses a `dispatch-pg` on any other image, one on the pinned image whose server's `shared_preload_libraries` lacks either library, including a container created before the script passed the argument, and one whose server runs with `pg_textsearch.compress_segments` on: a stopped container created without the compression argument is refused before the script starts it, and a running one is checked live.
It prints the move-aside commands that dump that container's databases and restore them into a new container on the pinned image with both libraries preloaded.
The database retains the migrated schema; tests only truncate rows they create.

