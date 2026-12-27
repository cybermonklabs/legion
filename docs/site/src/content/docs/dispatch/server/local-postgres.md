---
title: Local Postgres
---
## Local Postgres

Start the local database once:

```sh
cd packages/envoy
./scripts/dev-postgres.sh
```

Use the printed URL as `DATABASE_URL` for development and as `DISPATCH_TEST_DATABASE_URL` for Dispatch's Go tests; the broker's read `BROKER_TEST_DATABASE_URL`.
Run again, the script reuses the same `dispatch-pg` container, and starts it where it is stopped, unless it refuses it (below).
The migrations need the `vector` and `btree_gin` extensions, and create them where the login may.
The boot tries to create `pg_textsearch` where the server loads its library; on a database without the extension, Dispatch [ranks keyword search with PostgreSQL's built-in text search](/legion/dispatch/server/search/#ranking-without-pg_textsearch).
Keep the library loaded for a database that already holds the extension, or Dispatch refuses to start on it.
Preload `pg_stat_statements` for the tests that read statement costs, and set `max_prepared_transactions` to at least 10 for the tests that prepare a transaction, some of which skip without it.
The script supplies these server settings.
Its `shared_preload_libraries` argument replaces the image's own argument, so it lists both libraries.
Keep `pg_textsearch.compress_segments=off`: version 1.5.1 cannot read a compressed posting block near a segment's end.
On Cloud SQL, enabling the database flag `cloudsql.enable_pg_textsearch` restarts the instance.
The script refuses a container on another image or PostgreSQL major, with less than 1 GiB of shared memory, or without these settings.
If it refuses yours, follow the procedure that it prints; it does not replace that container for you.

