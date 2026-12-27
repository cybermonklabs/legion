---
title: Local Postgres
---
## Local Postgres

Start the local database once:

```sh
cd packages/envoy
./scripts/dev-postgres.sh
```

Use the printed URL as `DATABASE_URL` for development and as `DISPATCH_TEST_DATABASE_URL` for the Go tests.
The migrations need the `vector` and `btree_gin` extensions and create them.
The boot creates `pg_textsearch` where the server loads its library and lets the login create it; on a database without the extension, Dispatch [ranks keyword search with PostgreSQL's built-in text search](/legion/dispatch/server/search/#ranking-without-pg_textsearch).
Keep the library loaded for a database that already holds the extension, or Dispatch refuses to start on it.
Preload `pg_stat_statements` for the priorities read-bound tests, and enable prepared transactions for the event-horizon tests.
The script supplies these server settings.
Its `shared_preload_libraries` argument replaces the image's own argument, so it lists both libraries.
Keep `pg_textsearch.compress_segments=off`: version 1.5.1 cannot read a compressed posting block near a segment's end.
On Cloud SQL, enabling the database flag `cloudsql.enable_pg_textsearch` restarts the instance.
If the script refuses an existing container, follow its printed dump-and-restore procedure; it does not replace that container for you.

