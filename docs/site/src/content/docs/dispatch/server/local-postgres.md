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
The script preloads `pg_stat_statements` and `pg_textsearch` with `-c shared_preload_libraries=pg_stat_statements,pg_textsearch`, replacing the image's own preload argument, and turns `pg_textsearch`'s segment compression off with `-c pg_textsearch.compress_segments=off`: `pg_textsearch` 1.5.1 cannot read a compressed posting block near a segment's end ([Search](/legion/dispatch/server/search/)).
On Cloud SQL, the database flag `cloudsql.enable_pg_textsearch` loads `pg_textsearch`, which restarts the instance.

