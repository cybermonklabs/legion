---
title: Local Postgres
---
## Local Postgres

Start the local database once:

```sh
cd packages/envoy
./scripts/dev-postgres.sh
```

<<<<<<< base
Use the printed URL as `DATABASE_URL` for development and as `DISPATCH_TEST_DATABASE_URL` for Dispatch's Go tests; the broker's read `BROKER_TEST_DATABASE_URL`.
Run again, the script reuses the same `dispatch-pg` container, and starts it where it is stopped; it can refuse it (below).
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
||||||| f6f9f244
It prints the `DATABASE_URL` to use for development and tests.
Run again, it reuses the same `dispatch-pg` container, and starts it where it is stopped, unless it refuses it (below).
The container runs its pinned image, pgvector on PostgreSQL 18 with `pg_textsearch` 1.5.1; the migrations need its `vector` extension, and the BM25 ranking of a search needs `pg_textsearch`.
The script preloads `pg_stat_statements` and `pg_textsearch` with `-c shared_preload_libraries=pg_stat_statements,pg_textsearch`, replacing the image's own preload argument, and turns `pg_textsearch`'s segment compression off with `-c pg_textsearch.compress_segments=off`: `pg_textsearch` 1.5.1 cannot read a compressed posting block near a segment's end ([Keyword search of the present](/legion/dispatch/server/search/)).
The priorities read's bound test, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, reads each statement's database time from `pg_stat_statements` and stops where that module is not preloaded.
The script also starts the server with `-c max_prepared_transactions=10`, since four tests prepare transactions, which PostgreSQL allows none of by default: `TestAPreparedTransactionThatWritesNoEventHoldsNoHorizon` and `TestAnObservationFindsAnEventWriterThatPreparesDuringItsRead` in `internal/dispatch/events`, and `TestMeaningVectorOwnerRepairPreparedTransaction` and `TestMeaningVectorRepairNamesStalledTransactions` in `internal/dispatch/store`.
The first fails without them; the other three skip.
The migrations also need `btree_gin`, a contrib extension that PostgreSQL includes.
The migrations create `vector` and `btree_gin`, and the boot creates `pg_textsearch`.
`pg_textsearch` provides the BM25 index access method that a [search of the present](/legion/dispatch/server/search/) ranks its keyword half by.
On a server that does not load it in `shared_preload_libraries`, Dispatch ranks with PostgreSQL's built-in text search and the boot logs why ([Ranking without pg_textsearch](/legion/dispatch/server/search/#ranking-without-pg_textsearch)).
A database that already holds the extension needs the library: Dispatch refuses to start on it without.
On Cloud SQL, the database flag `cloudsql.enable_pg_textsearch` loads it, which restarts the instance.
The script refuses a `dispatch-pg` on any other image or PostgreSQL major.
It also refuses a running or stopped container with less than 1 GiB of shared memory at `/dev/shm`, which Docker sizes when it creates the container.
It refuses a stopped `dispatch-pg` on the pinned image that was created without `-c pg_textsearch.compress_segments=off`, and does not start it, since the server takes that setting from the arguments the container was created with.
It refuses a running `dispatch-pg` on the pinned image, or one it has just started, whose server reports `max_prepared_transactions` below 10, whose server does not preload both `pg_stat_statements` and `pg_textsearch` (above), such as one created before the script passed the preload argument, or whose server reports `pg_textsearch.compress_segments` as anything but `off`.
Each refusal prints the commands to dump the databases and restore them into a new container on the pinned image, with 1 GiB at `/dev/shm`, both libraries preloaded, compression off, and 10 prepared transactions allowed.
The script never stops, renames, removes or recreates the old container itself.
The database retains the migrated schema; each Postgres-backed Go test runs on a database of its own, cloned on the same server from a migrated template ([`storetest`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/storetest/storetest.go)).
=======
It prints the `DATABASE_URL` to use for development and tests.
Run again, it reuses the same `dispatch-pg` container, and starts it where it is stopped, unless it refuses it (below).
The container runs its pinned image, pgvector on PostgreSQL 18 with `pg_textsearch` 1.5.1; the migrations need its `vector` extension, and the BM25 ranking of a search needs `pg_textsearch`.
The script preloads `pg_stat_statements` and `pg_textsearch` with `-c shared_preload_libraries=pg_stat_statements,pg_textsearch`, replacing the image's own preload argument, and turns `pg_textsearch`'s segment compression off with `-c pg_textsearch.compress_segments=off`: `pg_textsearch` 1.5.1 cannot read a compressed posting block near a segment's end ([Keyword search of the present](/legion/dispatch/server/search/)).
The priorities read's bound test, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, reads each statement's database time from `pg_stat_statements` and stops where that module is not preloaded.
The script also starts the server with `-c max_prepared_transactions=10`, since five tests prepare transactions, which PostgreSQL allows none of by default: `TestAPreparedTransactionThatWritesNoEventHoldsNoHorizon` and `TestAnObservationFindsAnEventWriterThatPreparesDuringItsRead` in `internal/dispatch/events`, and `TestAKeyFillWaitsForNoTransactionOfAnotherDatabase`, `TestMeaningVectorOwnerRepairPreparedTransaction` and `TestMeaningVectorRepairNamesStalledTransactions` in `internal/dispatch/store`.
The first fails without them; the other four skip.
The migrations also need `btree_gin`, a contrib extension that PostgreSQL includes.
The migrations create `vector` and `btree_gin`, and the boot creates `pg_textsearch`.
`pg_textsearch` provides the BM25 index access method that a [search of the present](/legion/dispatch/server/search/) ranks its keyword half by.
On a server that does not load it in `shared_preload_libraries`, Dispatch ranks with PostgreSQL's built-in text search and the boot logs why ([Ranking without pg_textsearch](/legion/dispatch/server/search/#ranking-without-pg_textsearch)).
A database that already holds the extension needs the library: Dispatch refuses to start on it without.
On Cloud SQL, the database flag `cloudsql.enable_pg_textsearch` loads it, which restarts the instance.
The script refuses a `dispatch-pg` on any other image or PostgreSQL major.
It also refuses a running or stopped container with less than 1 GiB of shared memory at `/dev/shm`, which Docker sizes when it creates the container.
It refuses a stopped `dispatch-pg` on the pinned image that was created without `-c pg_textsearch.compress_segments=off`, and does not start it, since the server takes that setting from the arguments the container was created with.
It refuses a running `dispatch-pg` on the pinned image, or one it has just started, whose server reports `max_prepared_transactions` below 10, whose server does not preload both `pg_stat_statements` and `pg_textsearch` (above), such as one created before the script passed the preload argument, or whose server reports `pg_textsearch.compress_segments` as anything but `off`.
Each refusal prints the commands to dump the databases and restore them into a new container on the pinned image, with 1 GiB at `/dev/shm`, both libraries preloaded, compression off, and 10 prepared transactions allowed.
The script never stops, renames, removes or recreates the old container itself.
The database retains the migrated schema; each Postgres-backed Go test runs on a database of its own, cloned on the same server from a migrated template ([`storetest`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/storetest/storetest.go)).
>>>>>>> source

