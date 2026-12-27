---
title: "to_regclass under an advisory lock taken after BEGIN answers from a stale catalog cache, so decide a table's existence with a fresh catalog read"
category: database-issues
tags:
  - postgres
  - migration
  - advisory-lock
  - catalog-cache
  - concurrency
date: 2026-12-25
status: active
module: packages/daemon/internal/platform/pg
problem_type: database_issue
component: database
severity: high
symptoms:
  - "Runners after the first that migrate one empty database at once fail: apply migration 0001_init.up.sql: ERROR: relation \"schema_version\" already exists (SQLSTATE 42P07)"
root_cause: concurrency
resolution_type: code_fix
related_issues:
  - "sjawhar/legion#13672"
  - "INFRA-9156"
---

# to_regclass under an advisory lock taken after BEGIN answers from a stale catalog cache

- A migration runner that asks "does the version table exist?" with `to_regclass('t')` (or a
  `'t'::regclass` cast) under a `pg_advisory_xact_lock` it takes inside its transaction can get
  "no" for a table another runner committed while it waited. It then runs the migration that
  creates the table again and fails with SQLSTATE 42P07.
- The wrong answer comes from the backend's catalog cache. A lookup earlier on the same backend
  (here the runner's own read-only start-up read, before the winner committed) cached "no such
  table". The transaction then began, waited on the advisory lock while the winner committed, and
  `to_regclass` answered from that cached entry.
- Decide existence with a fresh catalog read: `pg_catalog.pg_class` joined to `pg_namespace`,
  with no filter on the relation's kind. For an unqualified name, read over
  `nspname = any (current_schemas(true))`, ordered by `array_position(current_schemas(true),
  nspname)`, which is where the name resolves. An unqualified name resolves to the first relation of
  any kind, a view included, so `pg_tables`, which lists only tables, can name a different
  relation than the one reads and inserts reach. Let one helper name that relation, and its kind,
  for every reader that needs it, so an existence check and a column-type read cannot disagree
  about the search path, and change the relation only when it is a table.
- Two designs do not have the cache failure:
  - Take the lock before BEGIN. Dispatch's runner polls a session advisory lock with
    `pg_try_advisory_lock` in autocommit statements, then begins. Its transaction starts after the
    winner committed, and a transaction start refreshes the cache.
  - Create the table with `create table if not exists` under the lock, with no read first to
    decide. The broker's runner does this. The lookup of `create table` takes the schema's lock,
    which refreshes the cache.
- A runner whose transaction takes the lock after BEGIN must also ask for read committed
  (`pgx.TxOptions{IsoLevel: pgx.ReadCommitted}`), not take the database's
  `default_transaction_isolation`. At repeatable read the statement that takes the lock fixes the
  snapshot before it waits, so every read under the lock misses what the winner committed, and
  each runner applies every pending migration again. Both the daemon's runner and the broker's
  had this fault.
- The same holds for runtime writes. At repeatable read an `insert … on conflict` that meets a
  row, or an update of a row, that another process committed after the statement's snapshot fails
  with SQLSTATE 40001 instead of doing nothing or updating. The broker and Dispatch therefore send
  `default_transaction_isolation = 'read committed'` in each connection's startup parameters
  (pgx `RuntimeParams`). Every statement or transaction that names no level then runs at read
  committed, whatever the database's default, and `DISCARD ALL` keeps it. A transaction that
  needs repeatable read asks for it.
- Pin it with a test that starts N processes at once, each with its own pool, on one fresh
  database for several rounds, and wants each migration applied once with no error. Run it with
  the database default at read committed and at repeatable read. Add a case with the table in a
  later schema of the search path and an empty schema ahead of it.

## Why the cache is stale (PostgreSQL 18, `REL_18_STABLE`)

The files below are in the PostgreSQL repository, not this one.

- `to_regclass` looks the name up with no lock: `RangeVarGetRelid(rv, NoLock, false)`
  ([regproc.c:1783](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/utils/adt/regproc.c#L1783)).
  `RangeVarGetRelidExtended` returns at `if (lockmode == NoLock) break;`
  ([namespace.c:562](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/catalog/namespace.c#L562)).
  That is before the step that accepts invalidation messages "to flush any negative catcache
  entries that may be lingering"
  ([namespace.c:582-590](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/catalog/namespace.c#L582-L590)).
- `pg_advisory_xact_lock` only calls `LockAcquire`
  ([lockfuncs.c:649-656](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/utils/adt/lockfuncs.c#L649-L656)).
  Nothing in that file accepts invalidation messages.
- A transaction start accepts them: `AtStart_Cache`
  ([xact.c:1168-1170](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/access/transam/xact.c#L1168-L1170)),
  called at [xact.c:2221](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/access/transam/xact.c#L2221).
- `create table` resolves its name through `RangeVarGetAndCheckCreationNamespace`, which takes the
  schema's lock
  ([namespace.c:813](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/catalog/namespace.c#L813)).
  `LockDatabaseObject` then accepts invalidation messages
  ([lmgr.c:1022](https://github.com/postgres/postgres/blob/REL_18_STABLE/src/backend/storage/lmgr/lmgr.c#L1022)).
  This is why the second `create table` sees the table that `to_regclass` missed.
- A statement that reads `pg_class` scans the catalog with its own snapshot, so in READ COMMITTED
  it sees every relation committed before it started.

## Evidence

- The daemon's migration runner (`Pool.Migrate`, `packages/daemon/internal/platform/pg/migrate.go`)
  on main a4651cf727f2: 6 rounds of 4 processes on `migrations.All()[:3]` gave 18 errors, 3 in
  each round, all `relation "schema_version" already exists (SQLSTATE 42P07)`
  (`TestConcurrentMigratesOfAnEmptyDatabaseApplyEachMigrationOnce`). With the check reading the
  catalog, it gave 0. sjawhar/legion#13672 fixes this.
- Control for the mechanism: main's runner with its start-up read removed (`recorded = nil` in
  place of `recordedVersions`) passes the same test with 0 errors. The stale entry therefore comes
  from that earlier read on the same backend.
- The same mechanism broke the agent harness's log store on INFRA-9156's branch (finding F2 of that
  branch's review). Its fix, in `packages/daemon/internal/agentsession/sessionlog/pg.go` on the
  unmerged branch `INFRA-9156-harness-core`, reads `pg_catalog.pg_tables` over
  `any (current_schemas(true))`.
- A second fault of the same family: the runner's widening of `schema_version.version` to bigint
  read the column type in `current_schema()` only. With an empty schema ahead of `public` in the
  search path, the first migration with a timestamped version did not widen the column, and the
  insert of its version failed with `integer out of range (SQLSTATE 22003)`
  (`TestConcurrentMigratesFindSchemaVersionThroughTheSearchPath`).
- A fault in an earlier version of that fix: the lookup read `pg_tables`. With a view named
  `schema_version` over a bigint ledger ahead of an integer `public.schema_version` table, reads
  and inserts went through the view while the lookup named `public`, and the widening altered the
  unrelated table to bigint. Reading `pg_class` with no kind filter names the view; the widening
  then leaves it alone (`TestAViewNamedSchemaVersionAheadOfATableTakesTheVersions`).
