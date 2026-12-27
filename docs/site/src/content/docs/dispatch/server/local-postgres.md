---
title: Local Postgres
---
## Local Postgres

Start the local database once:

```sh
cd packages/envoy
./scripts/dev-postgres.sh
```

Use the printed `DATABASE_URL` for development and tests.
The database needs the `vector`, `btree_gin` and `pg_textsearch` extensions; Dispatch's migrations create them.
Preload `pg_textsearch` before migrating, or its extension cannot be created.
Preload `pg_stat_statements` for the priorities read-bound tests, and enable prepared transactions for the event-horizon tests.
The script supplies these server settings.
Its `shared_preload_libraries` argument replaces the image's own argument, so it lists both libraries.
Keep `pg_textsearch.compress_segments=off`: version 1.5.1 cannot read a compressed posting block near a segment's end.
On Cloud SQL, enabling the database flag `cloudsql.enable_pg_textsearch` restarts the instance.
If the script refuses an existing container, follow its printed dump-and-restore procedure; it does not replace that container for you.

