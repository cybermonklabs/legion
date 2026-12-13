# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
A value's own arithmetic stays beside the value.

## What the unit step counts and skips

Each of the five static native legs runs the packages `.github/go-legs.yaml` gives it.
`.github/scripts/go_legs.py` checks the current package listing and gives an unlisted package to leg 5 with a warning.
The native command pipes those packages to `packages/envoy/scripts/database-skips.sh --timeout 20m --skip ... --count-table`.
The skip counter runs `go test -json -count=1`, keeps its events, and holds the database broker suites
(`./internal/cipher/...`, `./cmd/cipherd/`, and `./internal/holdrecord/`) to run with `BROKER_TEST_DATABASE_URL` set and to skip nothing,
except the airlock's model comparisons named in `EXPECTED_SKIPS`.
A missing run of a table package is `database_skips=UNKNOWN` and fails.
A leg holding no table package reports `database_skips=NONE`, while a failed test of any package fails the leg.
The other units of this workflow keep their Bazel execution.

The native command's anchored `--skip` leaves the following rows out of the unit legs:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  envoy-go-build runs both as a `go_test_part`, the first with `--check`;

- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips runs as
  targets of its skips unit, in one build and environment, and whose `test.log` its count step reads
  ([What the backend count counts](#what-the-backend-count-counts));

- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads;

- the two released-client tests of `cmd/cipherd`.
  `TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer` runs an actual released scalar introspection client against this checkout's broker.
  `TestThePreviousScalarProducerResponse` runs that client against the same release's own broker and captures its answers.
  Each skips unless `BROKER_TEST_RELEASED_CLIENT` names a built release, so here each would be a skip the count fails on.
  No CI job runs them: they run against each release that production serves on a build Job, by the commands of [build-released-scalar-client.sh](../../packages/envoy/scripts/README.md#build-released-scalar-clientsh).

## How the native package assignments are validated

Both native callers request only the `packages/envoy` entry of `.github/go-legs.yaml`.
`.github/scripts/go_legs.py` reads that entry and validates its package placement against `go list ./...` before printing a leg's arguments.
The package and test listings use `go_build_tags.go_environment()`, which drops the caller's Go toolchain, platform and flag settings and disables the user's `go env -w` file with `GOENV=off`.
The helper resolves the module's toolchain once with `go env GOROOT` before the offline package listing, then runs the listings with that binary and `GOTOOLCHAIN=local`.
Every package has one place: one whole-package leg, all test groups of one job, or `elsewhere` with the job that runs it.
The Envoy race and API entries remain part of that placement validation even though their jobs execute through Bazel.

The `twice` mapping is the exception to one place: each named package has a reason and runs once in each of exactly two jobs.
It cannot also be in `elsewhere`, and each job either runs the whole package once or splits it into distinct groups.
An undeclared duplicate, a malformed placement, a named package absent from the listing, or an invalid `twice` placement is an error.
The helper also rejects a native job's empty legs and any mismatch between its manifest leg numbers and the launched matrix.
On an error it prints no test arguments, so the caller's `pipefail` and `xargs -r` prevent a partial or empty test run from passing.

The entry must name a job under `unlisted` whose last leg runs whole packages.
A package in the current listing but in no placement runs in that job's last leg, after its listed packages, with a warning in every leg.
For Envoy this is leg 5 of `envoy-go`; a new package therefore still runs before its assignment is added.
Add, remove, rename or move its assignment in the same change as the package so its chosen leg and timing remain explicit.
The document-service test groups have their own [native validation rules](ci-job-envoy-go-race-docs.md#how-the-native-test-groups-are-validated).

## Why leg 2 fetches a query baseline

`.github/go-legs.yaml` puts `internal/cipher/requests` in leg 2.
`TestTheNewQueriesAnswerWhatTodaysAnswer` and `TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase` compare the head's reads with the selected baseline's.
Both read the baseline's query definitions through `baselineReadQueries`, which resolves `BASELINE_SHA` with `testbaseline.Commit` and reads the commit's files with `git show`.
`testbaseline.Commit` fails the test when `BASELINE_SHA` is unset or names a commit the checkout does not hold, so neither test passes without the baseline.

The package's large-corpus bounds, `TestReuseReadsWithinTheWholeCallAllowance` and `TestPendingPageAccountingStaysWithinApprovedBounds`, read no baseline.
Both build `hotReadFixture` in the test process on the `BROKER_TEST_DATABASE_URL` server, the job's shared `postgres` service.
`storetest.Open` copies the fixture's database from a template migrated by `Store.MigrateAll`, the method the broker's `migrate` command runs.
`storetest.BulkFixture` loads the fixture's history of a million grants, then runs `Store.MigrateAll` again and fails unless it reports the pending membership ready.
`newAccountingFixture` also fails on a server whose PostgreSQL major is not 18.

After the `go-envoy-test` restore, leg 2 alone selects and fetches its baseline with
`.github/scripts/edited-migrations-base.sh`, as envoy-go-build's migration-base step does.
The selector fetches the commit and its files into the shallow checkout, so the tests can resolve
`BASELINE_SHA` and read the baseline's SQL with `git show`.
The selector's header describes its event rules.

The bypass check passes the commit main pointed at before the push as `migration-base`.
CI reads it through two routes, so a change to the input's name or to what the bypass check passes changes both:
the inputs forwarded to the jobs below and the event payload read by `packages/dispatch/web/scripts/clone-gate.ts#baseCommit`.

`.github/workflows/ci.yaml#migration-base` is forwarded to envoy-go-build, envoy-go, text-checks and broker-multiprocess.
Each runs `.github/scripts/edited-migrations-base.sh` to select and fetch the base into its checkout.
envoy-go-build uses it for the edited-migrations check, the pmdoc differential and the migration lint.
envoy-go's leg 2 passes it as `BASELINE_SHA` to the requests tests that read the baseline's SQL.
text-checks compares the move registry (tools/moves/registry) with that base, and
broker-multiprocess passes it as `BASELINE_SHA` for its lock/schema compatibility tests,
through its catalog entry's `--test_env=BASELINE_SHA`.
On a dispatch with the input, each uses the named commit.
The `changes` job's scope step refuses a dispatch on main without it, naming the input, since the base step could not tell what the run lands.
A dispatch on another branch without it uses the branch's merge base with main.

“Select the query baseline” passes the commit to the unit step's `BASELINE_SHA` through `GITHUB_OUTPUT`, rather than to every later step through `GITHUB_ENV`.

## Why leg 2 starts a second Postgres service

`internal/cipher/requests`' `TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase` compares the shared blocks each changed read and its merge-base counterpart read, on one warmed connection of their own.
Leg 2 starts the `hot-reads-postgres` service for that test alone, and the unit step names it in `HOT_READS_COMPARISON_DATABASE_URL` (host port 5433); the test opens its store there with `storetest.OpenOn`.

No other test may use it.
On the shared `postgres` service the other tests of the leg's packages run beside the measurement, and their work can make repeated runs of one statement on one connection read different blocks, so the comparison would read their load rather than the statement.
No other test reads the variable, and no step but its read-back and that one test reaches the service: the connection sampler, the round-trip probe and the CPU record are given `postgres` alone.

It is the shared service's image, the digest of `.github/ci-images.yaml`'s pgvector-textsearch row, with the same `env`, `command:` line and `options`, so it runs the same PostgreSQL major, extensions and settings as the server every other test runs on, and a run installs no package for it.
The comparison counts only on that major: the test reads `server_version_num` on both servers and fails before it builds its fixture when their majors differ, so a server of another major fails the test rather than being measured.

A service whose image is an empty string does not start.
The matrix's `include` gives leg 2 alone `comparison.postgres`, and the service's image, its read-back step's `if:` and the variable's value are all keyed on that one flag, so legs 1, 3, 4 and 5 start no second container, run no read-back for it and get an empty variable.
The include names leg 2's existing combination, so it adds no job, and `strategy.job-total`, which the unit step hands `.github/scripts/go_legs.py`, stays 5.
The flag is a matrix object rather than `matrix.leg == 2` because `.github/scripts/check-ci-images.sh` reads a conditional service image only in the form `${{ matrix.<name>.<flag> && '<image>' || '' }}` (`.github/scripts/check-ci-images.sh#SERVICE_IMAGE_IF`).

## How the shared hot-read fixture prevents automatic maintenance

`hotReadFixtureOn` sets disposable heap and TOAST `autovacuum_enabled=false` before calling `newAppFixtureOn`, before even its launcher-credential and enrollment writes.
This also suppresses automatic ANALYZE; it does not suppress explicit ANALYZE or anti-wraparound maintenance.
The prevention inventory (`readPreventionRelations`) is `readFixtureRelations` plus `audit`: `pending_memberships`, `pending_membership_entries`, `pending_membership_generations`, `credential_requests`, `requests`, `request_secrets`, `enrollments`, `credential_request_events`, `credential_request_dismissals`, `grants`, `broker_schema_migrations`, `launcher_credentials`, `proof_jtis` and `audit`.
The 13 declared observer relations (`readFixtureRelations`) omit `audit`, keeping it outside permitted measured-read dependencies so `dependencyGap` still refuses any measured read of `audit`, while any maintenance on `audit` still invalidates the collection as an undeclared fixture relation.
The accounting evidence list (`accountingRelations`) remains separate and unchanged.
The migration table belongs in both lists because the selected baseline's reuse statement reads its migration-13 compatibility timestamp.
`audit` belongs in `readPreventionRelations` alone because the fixture's own request writer appends to it: each request that `Create` makes writes its `request.created` row there before anything is measured.
Its `jsonb` detail gives it a TOAST table, so prevention sets both the heap and the TOAST option, as it does for every other table that has TOAST.
The comparison still obtains its actual baseline SQL from `BASELINE_SHA` through `baselineReadQueries` and records each executed statement's SQL, bindings and fingerprint.
A conservative catalog-name audit includes referenced user SQL function and view definitions; an undeclared relation or unsupported function language is a prerequisite failure, not permission to omit a dependency.
This audit does not replace review of the selected SQL and its function bodies.

The same `BulkFixture` transaction creates ordinary `hot_enrollments` and `hot_history` with prevention options before populating them.
Their integer/UUID schemas have no TOAST; the comparison records and checks their actual catalog identities.
Population DML, keys, signatures and ordering remain unchanged.
The recipe remains source ANALYZE, bounded derivation of affected anchors with active-entry maintenance enabled, anchor/entry ANALYZE, commit, then the real `Store.MigrateAll` reconciliation and readiness check.
The explicit hot-fixture ANALYZE after reuse seeding, the no-index comparison's ANALYZE after the same index removals, and callers' other explicit ANALYZE positions remain unchanged.
There is no pre-write VACUUM, post-load VACUUM, drain, retry or normalization.
Small `newAccountingFixture` fixtures open the store, apply the same prevention, then call the original `newAppFixtureOn` path; large accounting fixtures inherit prevention from `hotReadFixtureOn`, with no late repeat DDL.

Four callers share this change: `TestReuseReadsWithinTheWholeCallAllowance`, `TestPendingPageAccountingStaysWithinApprovedBounds`, `TestReuseColdEndingLargeCorpus` and `TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase`.
The small logical-envelope control uses the same early-prevention recipe.
No production or shared-template setting changes.

`TestReadCollectionAuditPreventionPostgres18` checks the `audit` part on a disposable store with the same prevention call.
It names its target by its own catalog lookup of `audit`, not by `readPreventionRelations`, so a prevention list without `audit` fails the control rather than dropping its check.
It opens the read-only observer with `readFixtureRelations` and checks that `audit` stays absent from the declared relations and rejected by `dependencyGap`, while a declared relation such as `credential_requests` is accepted.
Before `newAppFixtureOn` writes anything, the observer's startup inventory must show `autovacuum_enabled=false` on the `audit` heap and on its actual TOAST table.
The control then makes a real request, finds its `request.created` row and checks both options again.
Re-enabling the heap option, or the TOAST option, makes the same check refuse.
The control checks options only and claims no absence of automatic maintenance: such a claim would need a real positive witness on a separate unprotected control, and missing activity earns no pass.

## Why the full accounting matrix runs before the parallel tests

`TestPendingPageAccountingStaysWithinApprovedBounds` does not call `t.Parallel()`, and its first line says why.
go test runs every top-level test that does not call `t.Parallel()` before it releases the paused parallel tests, and the package's `TestMain` lets 4 of those run at once (`requestsTestParallelism`).
As a parallel test, the whole one-times and tenfold matrix could wait for one of those slots while the package's one 20-minute deadline, the unit step's `--timeout 20m`, already ran.
In the sequential phase it holds no slot and waits on no parallel test, though it need not be the first test the binary calls.
Its body is unchanged: the one-times conditions, the explicit VACUUM among them, run first, then the same database is expanded tenfold and the tenfold conditions run.
Every other test of the package still runs under the same package clock: an earlier sequential test before the matrix, and the parallel tests after it rather than beside it.
So the whole package, not the matrix alone, must end within the 20-minute package deadline, the unit step's 30 minutes and leg 2's 48-minute job.
Other packages of the leg still share the runner and the `postgres` service.
This placement claims no time saved, no fit within the deadline and no physical preservation; backend reuse and physical outcomes are still observed and reported.
The times of the `run`, `pause` and `cont` events that test2json records for a test are when that output was collected, not exact moments a parallel slot was taken or given back.

## What the fixture's setup stages log

`storetest.BulkFixture`, `hotReadFixtureOn`, `newAccountingFixture` and `accountingObstructions` log each ordered setup operation through one helper, `storetest.SetupStages`.
A line starts `setup_stage event=start`, then `event=done` or `event=failed`, with the fixed `scope` and `name` of the stage, a sequence number local to its fixture operation and a UTC timestamp.
A done line adds the elapsed time, its timing classification and, for a SQL statement, the command tag and its row count; derivation reports the number of keys it was given beside the tag.
A failed line adds the elapsed time, its timing classification and the SQLSTATE only.
For `Exec`, `timing=operation` marks elapsed time from after its start log and start-checkpoint acknowledgement until the operation returns.
For `Run`, `timing=instrumented_end_to_end` marks elapsed time from before its start log until its callback returns.
That interval includes its own start checkpoint and any nested stages' checkpoint waits; it is not an execution-only measurement.
The start timestamp still precedes its checkpoint, and the done or failed timestamp precedes its own checkpoint.
Whole-test time and its timeout include all checkpoint storage waits, including completion checkpoints.
No line holds SQL text, a bound value or an error message, since those can carry fixture rows.
A stage with a start line and no done or failed line was interrupted, and a run that holds one is incomplete.
When `SETUP_STAGE_CHECKPOINT` is non-empty, it names an executable that must durably store and acknowledge each stage line by exiting successfully.
After logging, the helper synchronously sends the exact `setup_stage ...` text to its standard input, without a trailing newline, and waits up to 90 seconds before killing the process.
Every done and failed line is checkpointed before the helper returns, and every start line is checkpointed before the stage runs except `derive_batch` starts.
For sequential derivation pages, the previous page's acknowledged done line identifies the page that was running.
The executable's stdout and stderr are discarded.
A command that cannot start, exits non-zero, times out or exits on a signal logs only fixed `checkpoint_failed` metadata and fails the test immediately, so that attempt is incomplete even if its stage already ran.
With the variable unset or empty, the helper runs no checkpoint command and keeps the same stage log lines.
The stage helper itself changes no statement, order, transaction, bound or assertion.

Only `accountingObstructions`'s `large && factor == 10` `history_requests` INSERT uses adjacent ascending 128-block CTID ranges of the immutable temporary `accounting_grants` heap, with an open final range.
Its one `SetupStages.Run` counts the whole staging population once before processing ranges, independently of their predicates, and includes ordinary non-ANALYZE EXPLAIN validation and all INSERTs.
Its stage count and start/completion checkpoints do not grow with the number of ranges.
Every INSERT plan must use TID-range access for a multi-range heap; one range over a small heap may use a single sequential scan.
There is no per-range population count or count EXPLAIN.
`history_request_batch event=start` records each range's physical bounds before EXPLAIN and INSERT, without a command tag or affected count.
Its `event=done` line retains the native command tag and affected count; an INSERT's native error records `event=failed` with SQLSTATE only beside the bounds.
A range without a returned native result has no recorded tag or affected count.
The separate `history_request_batches` line reports the independently counted actual staging population and the sum of native affected counts, which must agree; it has no aggregate command tag.
There is no per-range clock, context, deadline or checkpoint subprocess.
The target expressions, staged identities, constraints, indexes, trigger state, outer transaction, later ANALYZE/derive/reconciliation order and measured read windows are unchanged.
`TestAccountingHistoryRequestBatches` uses small real-Postgres correctness heaps to check empty, exact-boundary and partial-final coverage and rollback after a late foreign-key refusal.
This fixture method establishes no runtime, physical-preservation or full-corpus result.

## What the no-index collection observer records

The main cases loop is one collection; each later measurement-control subtest is another.
Each has one independently owned connection with no tracer or inherited connect hook, startup `default_transaction_read_only=on`, and a fixed recorded catalog/statistics-only query set in `read_collection_test.go`.
It never executes a measured statement or reads or EXPLAINs a measured heap, index or TOAST relation.
Inventory reads use `pg_class`, `pg_namespace`, `pg_database`, `pg_proc` and `pg_language`; samples use `pg_stat_activity`, `pg_stat_progress_vacuum`, `pg_stat_progress_analyze`, the relation catalogs and runtime visibility settings.
The startup inventory also lists every ordinary and partitioned table of the connection's current schema, the fixture schema its `search_path` names, with each table's schema-qualified heap and TOAST names, OIDs and options.
That list is metadata only: it stays apart from the declared relations, makes no table protected and permits no dependency in the catalog-name audit, and the 10 ms samples never read it again.
Activity evidence includes PID, nullable `leader_pid`, database OID, backend type, state, waits, query ID and lifecycle timestamps, never activity query text or credentials.

A completed sample precedes the first measured connection attempt.
Measured and observer PIDs come only from BackendKeyData metadata.
Before the first measured statement, an observer sample pins the live connection's `backend_start`; this adds no SQL or warmup on that connection.
Recorded samples retrospectively classify startup, and each measured connection has its own startup, connect, close and observed-absence boundaries.
A changed `backend_start` or a PID after observed exit is not exempt.
The observer accepts a parallel worker as measured only when its database, PID and `backend_start` identify its incarnation and its `leader_pid` resolves in the same sample to a visible fixture-database leader whose exact PID and pinned `backend_start` pass a measured lifetime's startup and exit gates.
Because `pg_stat_get_activity` does not read a worker and its leader atomically, worker ownership rests on consistent samples rather than an atomic witness.
If later evidence shows consistent samples cannot distinguish a foreign worker from a measured worker, treat that finding as a design conflict rather than relaxing these rules.
During startup, a worker incarnation whose state is NULL before its first active sample is owned only if every sample containing that incarnation names the same exact measured leader.
The observer tracks that startup worker's own disappearance even if it is never observed active, and NULL state never proves activity.
During shutdown, a missing `leader_pid` continues ownership only for the same worker incarnation of a pair already verified while active, and only while that exact measured leader stays visible.
The shutdown rule never waives the startup rule's every-sample link requirement.
The observer revalidates the worker-to-leader pair in every sample showing the worker and records its verified leader identity, startup-NULL flag, first active send time and observation bounds.
Timing, wait events, query IDs, database OID and `backend_type` alone never establish ownership.
Missing, invisible, ambiguous or changed leader identity, an inconsistent startup link, a database mismatch, ambiguous worker identity, PID reuse and reappearance after observed exit fail the collection under worker-specific reasons.
Each measured worker must disappear in a later successful sample, or its PID must appear with a different `backend_start`, within the existing endpoint bound.
Client close, leader exit and an idle visit do not prove worker exit.
Worker attribution bypasses no visibility, tracking, liveness, vacuum, unattributed-actor or other independent failure.
Workers of unmeasured leaders remain unmeasured, and active or NULL-state ones fail for their own PIDs.
No historical collection becomes valid under this method, and earlier samples without `leader_pid` gain no retrospective attribution.
The observer continues through the final b4 and server-side close, including first_base, first_head and every within-collection gap.
The two original pool reuse lookups stay in their original position between collections, explicitly unobserved and with no pool-PID exemption.
SET, prepare, EXPLAIN, counters, deallocation, slot order, exact per-statement and total stability checks, and the head-to-base bound remain unchanged.

The observer samples every 10 ms; a read or scheduling gap above 250 ms invalidates the collection.
These are observer-liveness bounds, not read allowances or proof that no short event happened between samples.
Every sample's request/return and server times, read failure, lost interval, actor, vacuum and ANALYZE row is retained.
Missing statistics privilege, disabled tracking and ambiguous activity invalidate the collection.
So do any owned heap/TOAST vacuum, any fixture-database catalog vacuum, and any other active fixture-database backend.
Idle visits are retained but not mislabeled active; no visitor, maintenance worker or pool connection gets a blanket exemption.
Execution-time catalog blocks remain charged in Root plus OutsideRoot, with planning separate.
No failed observation or measured slot is retried or replaced.
Cancellation is bounded, the observer is joined and its connection closed before cleanup ends.

ANALYZE progress only adds refusals.
Each progress row keeps its PID, database, relation and phase, and the sample classifies the relation against this database's catalogs only for a row of this database.
So a row of another database is never attributed to the fixture, even where a file-copy clone gives its relation a fixture relation's OID.
A zero or NULL database is refused as `ambiguous_analyze_database`.
In the fixture database, an owned relation is refused as `owned_relation_analyze`, a system catalog as `system_catalog_analyze`, a relation the sample cannot resolve as `unresolved_fixture_analyze`, and any other relation as `ambiguous_fixture_analyze`.
No progress row, and no empty progress view, accepts an actor.
The activity and progress views are not read atomically.
So a backend whose state is NULL or unknown keeps its `ambiguous_backend_activity` refusal, and so does a NULL-state autovacuum worker that neither progress view shows.
The worker-ownership assessment sorts these reasons as it sorts the vacuum reasons: on an unrelated PID a reason is independent and keeps the collection invalid, and on the measured leader or a measured worker it defeats ownership.
ANALYZE evidence has the observer's limits: it cannot see an ANALYZE that began and ended between two samples, it attributes no past PID, and it makes no earlier collection valid.
The observer captures no query text or row payload and proves no absence of maintenance.

Both accounting physical-state readers match vacuum progress by fixture database OID and owned heap or TOAST OID, preserving their existing JSON fields.
Focused real controls use separate disposable databases, a file-copy clone with the same relation OIDs, and cost-delayed real VACUUM of only their control heaps/TOAST.
They assert own-relation vacuum reasons separately from active-client reasons and exclude the witnessed other-database vacuum.
Other focused controls cover a real catalog vacuum, idle/active visits, metadata-confirmed startup and exit, lost or blocked observation, restricted statistics visibility, tracer separation and server-enforced read-only startup.
The ANALYZE controls follow the vacuum pattern.
A cost-delayed real ANALYZE of a disposable control relation, in the control database and in its file-copy clone with the same OID, must show progress with the exact PID, database and relation.
The control database's ANALYZE must be refused as `owned_relation_analyze`, not only as an active backend, and the clone's must add no failure.
A cost-delayed real ANALYZE of `pg_catalog.pg_attribute` must be refused as `system_catalog_analyze`.
Parallel-worker controls force workers through settings on their own sessions and a small disposable control table, then assert actual sampled worker, leader PID and leader `backend_start` identities rather than plan text.
The real measured-leader control assesses worker ownership separately from whole-collection validity.
It verifies every witnessed measured worker's exact worker and leader incarnations, ordered observation bounds, active witness bound and observed server disappearance, and fails on any worker-specific, leader-lifetime or observer-premise failure.
It logs any unrelated foreign-actor or vacuum failure with its original PID, relation and reason while keeping the collection invalid, and it never publishes a passing ownership control as valid performance data.
The unmeasured-leader control requires rejection for each active worker's own PID.
Deterministic sample controls cover startup NULL-to-active and never-active-NULL exits, shutdown missing-link continuity, other-leader NULL-state workers, gone leaders, PID reuse, startup link inconsistencies, invalid identities, database mismatch, changed leaders, lifecycle gates, ambiguous state, unresolved worker exits and mixed-observation regressions that fail if independent foreign-actor, catalog-vacuum, undeclared-relation vacuum or ANALYZE guards are suppressed, or if an ANALYZE on the measured leader or a measured worker stops defeating ownership.
Deterministic ANALYZE controls cover owned, catalog, unresolved, unattributed, zero-database, NULL-database and other-database rows, and three NULL-state autovacuum worker variants decoded from the sample's JSON shape: both progress views empty, another database's ANALYZE row only, and the worker's own owned-relation ANALYZE row beside `ambiguous_backend_activity`.
These controls grant no full-corpus or performance result.
No lower-selection or physical-preservation credit, whether attributed to SQL, the fixture or both, is available before a paired full-corpus physical-state/backend-history report and parent review.

## Why leg 2 installs the PostgreSQL 18 server programs

`.github/go-legs.yaml` puts `internal/cipher/store/storetest` in leg 2.
Its native tests run on Postgres servers of their own (`ownServer`).
`TestAnInvalidTemplateIsMadeAgain` mutates `pg_database` to invalidate a template, so it must not share a server with another test process that uses that template.
`TestTheTemplateLockIsTheServersWhateverDatabaseTheURLNames` and `TestABuilderBehindAHeldTemplateLockGivesUpNamingIt` hold the server's template lock, which every broker test binary on a shared server takes to build its template.
The test process makes that server's data directory with `initdb` and starts and stops the server with `postgres`, native programs on the runner.
The job's services cannot stand in: each is a container that the runner starts before the first step, apart from the test process, with `postgres` shared by every test of the leg and `hot-reads-postgres` held for the comparison test alone ([above](#why-leg-2-starts-a-second-postgres-service)).

The programs must be of PostgreSQL 17 or later, the supported floor: the migrations' index builds pin `transaction_timeout`, which PostgreSQL 17 added (`packages/envoy/internal/pgmigrate/lock.go#indexBuildSettings`).
The runner image's own server programs are PostgreSQL 16, and Ubuntu noble carries no later major.
So “Install the PostgreSQL 18 server programs (storetest's own servers)” runs .github/scripts/install-postgres-18-server.sh.
That script installs PostgreSQL 18, the major of the services' image, from apt.postgresql.org; the floor stays 17, and a machine with 17 alone runs the tests too.

Leg 2 sets `STORETEST_POSTGRES_BIN=/usr/lib/postgresql/18/bin` at job scope.
The installer and native tests read that one value.
`packages/envoy/internal/cipher/store/storetest/ownserver_test.go#serverPrograms` selects only that directory when the value is nonempty.
It checks that `initdb` and `postgres` both run and print the same major, 17 or later.
A missing directory, incomplete pair, failed version command, older major or mixed majors returns `serverUnavailable` without discovery fallback.
Another supported pair on PATH, behind `pg_config` or in an installed directory cannot replace it.

Without a configured directory, local discovery keeps its order.
It tries PATH's `initdb` directory, then `pg_config --bindir`, then each `/usr/lib/postgresql/<major>/bin`, newest first.
The first directory with a supported pair wins.
An older discovered pair hides no newer installed pair.
Selection never combines programs from different directories or majors.
An unavailable pair fails the three owned-server tests on GitHub Actions and skips them elsewhere, naming the attempted programs.
An actual `initdb` bootstrap failure fails those tests everywhere, with its output.
The tests install nothing.
The step changes no PATH and writes no `GITHUB_ENV` or `GITHUB_PATH` line.

The script holds apt.postgresql.org's signing key to the SHA-256 that `packages/daemon/docker/worker.Dockerfile#ARG PGDG_KEY_SHA256` pins before apt reads one index the key signs, as daemon-go-race-rest's PostgreSQL step and envoy-go-race-api's client step do.
It sets `create_main_cluster = false` before the install, so apt creates and starts no cluster, which could take a port the job's services publish.
It installs `postgresql-18` with no recommended package and builds no extension: the three tests create none.
It ends by checking that `initdb` and `postgres` in `STORETEST_POSTGRES_BIN` each print 18.

The step runs in leg 2 alone, before the job's CPU record and round-trip probe start, so neither measures it.
Its own 5-minute bound holds the key's fetch, the index update and the install.
The job's `timeout-minutes` and `JOB_TIMEOUT_MINUTES` are one expression, 48 in leg 2 and 45 in the other legs: the sum written above `timeout-minutes` adds that bound for leg 2 alone.
Leg 2's 3 more minutes give no test more time: the unit step's 30 minutes and its package `--timeout` of 20m are unchanged, so a hung test still prints the dump that names it before the runner cancels the job.

## Why the unit leg samples its Postgres connections

“Unit test envoy Go package” runs each leg's packages in one native `go test`, with several test binaries using the same Postgres service at once.
Some binaries also run tests in parallel, with a database and connection pools for each test.
“Sample the service's connections while the unit tests run” counts the Postgres service's client connections every 2 s.
“Report the service's peak connections” prints the peak against `max_connections`, so a rise in concurrent connections can show up before Postgres refuses a connection with error `53300`.
Postgres's own background processes are not counted, and each sample counts one connection of the sampler's own.
The loop runs in the background past its own step, until the runner ends the job.

## What the backend count counts

Each named test runs once on each store the registry holds, as its subtest of that store (`aws`,
`gcp`, `memory`), and each store's rows run that store's own code: the store forms against the GCP
fake, the in-process AWS store and a memory secrets file (`onEachStore`), and the use chain against
a broker whose settings name each store, each row that runs the command reading the injection line
that names its store's kind (`source.withSettings`), all in `./cmd/cipher/`; and
`GET /v1/settings` answering each store's own fields beside the Google exchange audience, in
`./internal/cipher/api/`.
The two targets run only those tests, and the step counts the
passes of each on every store the registry's files name, so a test whose half on one store was
skipped or removed, or that lives in neither package, reads 0 there and fails, as the
verification's check c8 requires.

## What the database skip counter tests

The unit legs and envoy-go-race-api use the same skip counter for the module's database-backed packages.
The skip counter job runs `packages/envoy/scripts/database-skips.test.sh` as the Bazel target `//packages/envoy/scripts:database_skips_test` of its skips unit.
The harness plants a skipped test in ./internal/cipher/api/, ./cmd/cipherd/, ./internal/holdrecord/ and
./internal/dispatch/api/ through a Go overlay and
holds the counter to count it; holds it to database_skips=UNKNOWN with a variable unset
and on a report that shows no run (no test of its packages ran, or one package's did not);
holds it to failing on a failed test; holds its --timeout to ending a test binary; holds a
copy of it with one line of its expected-skip table deleted, in a temporary checkout of
this commit, to counting that test's skip; and holds its --count-table to counting the
table's packages among those it runs, to counting no skip of the others and failing on
their failures, and to database_skips=NONE for a run that holds no package of the table.
Each control stands beside a run the counter passes, and each run is narrowed with -run to
the tests it is about.

## Why the race-impossible step and job have these timeouts

`docs_norace_test`'s allowance adds 103 s of measured other work, 88.6 s for settlement past ygo's queue, 35.9 s for upload past the decode cap, and 28.7 s for the two room-heap tests (`TestAnEditedRoomHoldsOneCopyOfItsDocument` 26.97 s and `TestABlocksReadInstallsAndReusesTheResidentEntry` 1.76 s).
The two room-heap times are per-test times from one build Job with a 4-CPU quota and `GODEBUG=checkfinalizers=1`, not times on a CI runner.
The sum is about 256 s, not a measured whole-binary duration.
`api_pg_stat_test` measured up to 223 s.
`--test_timeout=480`, eight minutes, enforces that test allowance and is about 1.87 times the 256 s sum.

One measurement of the norace-target step, before the two room-heap tests joined `docs_norace_test`, took 322 s with its longest binary at 128 s, leaving about 194 s, about 3.2 minutes, for compilation; the step allows about 4 minutes for it.
Beside the Bazel step, the job holds about 2 minutes for setup, the second Postgres's 3-minute bound, 3 minutes for the CPU record and the round-trip probe's 7 (5+2).

## What the natslive step runs

internal/testnats runs its server in the test process, so its untagged tests, which a unit leg of envoy-go-legs runs, start no container.
“Test the container-backed NATS matrix (natslive)” runs `internal/testnats`'s tagged tests, including the two-image matrix that proves a rendered authorization on nats:2.15.1 (testnats.Image) and on testnats.HubImage (nats-server 2.15.3, the clustered hub's), which an in-process server cannot reproduce.
internal/bus has tests of its own there.
One is the consumer cap: the module links nats-server v2.15.1, the VM hub's, in process, which
caps a stream that sets no cap at a default of its own and takes a change of MaxConsumers
on a stream that already exists, so the raise of an uncapped ENVOY_NOTIFICATIONS to the
consumer cap this binary compiles and the keeper's restore of a cap an operator lowered
or unset are proved in process.
What is left for a real image is the pair of 2.10 cases -
the stream with no cap the binary must leave alone, and the refusal of the raise of a
lower cap, naming the field, the cap and the first server taking the change, each on the copy of nats:2.10 (testnats.LegacyImage) - and the
hub's own reconcile on the nats:2.15.3-alpine image the clustered hub runs.
The others are a session consumer's own messages behind other sessions' traffic on testnats.HubImage,
the listener's refusal of nats:2.10 (natsversion), and that refusal's control: on 2.10,
stepped past, the consumer loses its old-form message.
internal/cipher/natscallout has one too: that testnats.HubImage (2.15.3) lets a user with an empty publish allow list
publish anywhere, the fail-open its guard refuses, so the guard is shown able to fail
on the server production runs.
natsgrant and cmd/listener have the edge listener's: the
server refuses the edge's user a Dispatch event, and the edge listener starts, relays a
send and is reached by a role message through a shared listener under its rendered grant,
with no violation, and ends its start, naming its inbox prefix, under a grant without it;
natsgrant's rows of the `$JS.API.` reaches run on nats-server 2.15.1 (testnats.VMHubImage),
which has them, and on 2.15.3, which refuses them; a role message of the edge reaches
no holder of another project's role; and the relay socket's rows, most of the step's
time, run two edge listeners and the real broker with 30 s tokens, and carry frames and
receipts, refuse other sessions' subjects, and close the socket at a token's expiry,
a revoke, a Reset, a person's removal, a changed answer and an unreachable broker.
Each package runs only the tests its tag adds: `-tags natslive ./pkg` would re-run
the package's untagged tests, which already run elsewhere - natsgrant in a unit leg,
internal/bus and cmd/listener in envoy-go-race, and internal/cipher/natscallout and
internal/testnats in both -
so the configured plan gives the unit a `--test_filter` that `bazel-shards plan` reads off the
source when it plans (`tools/bazelci/configurations/tagged.go#TaggedFilter`), and no test name
is spelled here.
A package of the unit with no test of the bare tag, or a file whose constraint names the tag in
any other shape, fails planning, so the step never runs a filter that matches every test.
