# Notes for Envoy's Go test targets

Derivations for the checks and tagged targets of Envoy's Go tests, which the test legs of `.github/workflows/ci.yaml` run as ordinary Bazel targets wherever a change reaches them.

## What the backend count counts

Each named test runs once on each store the registry holds, as its subtest of that store (`aws`, `gcp`, `memory`), and each store's rows run that store's own code: the store forms against the GCP fake, the in-process AWS store and a memory secrets file (`onEachStore`), and the use chain against a broker whose settings name each store, each row that runs the command reading the injection line that names its store's kind (`source.withSettings`), all in `./cmd/cipher/`; and `GET /v1/settings` answering each store's own fields beside the Google exchange audience, in `./internal/cipher/api/`.
The two targets `//packages/envoy/cmd/cipher:cipher_backend_count_test` and `//packages/envoy/internal/cipher/api:api_backend_count_test` run only those tests, and each runs its count after its tests pass, as its `check` (`bazel/go/defs.bzl`): `packages/envoy/scripts/backend-count-check.sh` converts the target's own log and runs `packages/envoy/scripts/backend-count.sh --report` over it, which counts the passes of each test on every store the registry's files name, so a test whose half on one store was skipped or removed, or that lives in neither package, reads 0 there and fails the target, as the verification's check c8 requires.

## What the database skip counter tests

The skip reader, `packages/envoy/scripts/database-skips.sh`, judges in CI the database skips of every Go test target of the broker's packages, of the Dispatch API's race targets and of `mergebotgithub_test`, so every line of its `EXPECTED_SKIPS` table has a target that reads it.
`database-skips-check.sh` is the `check` of `api_test`, `api_group1_test`, `api_group2_test`, `api_dispatch_cli_test` and `api_access_plan_test` (`packages/envoy/internal/dispatch/api/BUILD.bazel`), of every Go test target of `internal/cipher/...`, `cmd/cipherd` and `internal/holdrecord`, and of `mergebotgithub_test` (`internal/dispatch/mergebot/mergebotgithub`).
After a target's tests pass it converts the target's own log to test2json events with `//bazel/go:test2json`, the Go SDK's `test2json`, which one Bazel action builds from the SDK that `go.work` selects and the check's target holds in its data.
It runs the reader's `--report` over those events, naming the target's package with `--package`, so it reads no checkout and runs no `go` command, and runs in the sandbox of a target that starts its own servers.
`EXPECTED_SKIPS` names exact roots whose required inputs or subprocess invocations ordinary CI does not supply.
`TestReuseColdEndingLargeCorpus` needs `HOT_READS_COLD_REUSE_SCALE=1x` or `10x` on an external large-corpus runner.
Its expected skip is not evidence that the required large-corpus measurement ran or passed.
`api-no-database-skips.sh`, the `check` of `api_no_database_test`, holds that target's skips to the reader's `EXPECTED_SKIPS` table.
The Bazel target `//packages/envoy/scripts:database_skips_report_test` runs the reader's contract test, `packages/envoy/scripts/database-skips-report.test.sh`, in a test leg of ci.yaml.
It reads only the recorded test2json reports in `packages/envoy/scripts/fixtures/database-skips/` and runs no `go` command: a passing report passes, a planted unexpected skip fails naming it, an expected skip passes, a report with no test of the package reads UNKNOWN, a failed test fails, and `-run=` and `-skip=` narrow which `EXPECTED_SKIPS` lines a report must hold.
Each failing case stands beside a report the reader passes.
The Bazel target `//packages/envoy/scripts:go_test_checks_test` runs `packages/envoy/scripts/go-test-checks.test.sh`, which runs `database-skips-check.sh`, `backend-count-check.sh` and `require-one-go-test-pass.sh` as `bazel/go/wrapper.sh` runs a check, over the recorded logs in `packages/envoy/scripts/fixtures/check-logs/`.
An expected skip passes and a planted one fails, a test that passed on every store passes and one with a store skipped fails, the one test passed passes and skipped fails, and each check converts with the `test2json` its target's runfiles hold and never runs a `go` on `PATH`.

## What the natslive targets run

`internal/testnats` runs its server in the test process, so its untagged tests, which its ordinary targets `testnats_test` and `testnats_plain_test` run, start no container.
The natslive targets run each package's tagged tests, `internal/testnats`'s among them, including the two-image matrix that proves a rendered authorization on nats:2.15.4 (testnats.Image) and on testnats.HubImage (nats-server 2.15.4-alpine, the clustered hub's), which an in-process server cannot reproduce.
internal/bus has tests of its own there.
One is the consumer cap: the module links nats-server v2.15.4, the clustered hub's, in process, which caps a stream that sets no cap at a default of its own and takes a change of MaxConsumers on a stream that already exists, so the raise of an uncapped ENVOY_NOTIFICATIONS to the consumer cap this binary compiles and the keeper's restore of a cap an operator lowered or unset are proved in process.
What is left for a real image is the pair of 2.10 cases - the stream with no cap the binary must leave alone, and the refusal of the raise of a lower cap, naming the field, the cap and the first server taking the change, each on the copy of nats:2.10 (testnats.LegacyImage) - and the hub's own reconcile on the nats:2.15.4-alpine image the clustered hub runs.
The others are a session consumer's own messages behind other sessions' traffic on testnats.HubImage, the listener's refusal of nats:2.10 (natsversion), and that refusal's control: on 2.10, stepped past, the consumer loses its old-form message.
internal/cipher/natscallout has one too: that testnats.HubImage (2.15.4) lets a user with an empty publish allow list publish anywhere, the fail-open its guard refuses, so the guard is shown able to fail on the server production runs.
natsgrant and cmd/listener have the edge listener's: the server refuses the edge's user a Dispatch event, and the edge listener starts, relays a send and is reached by a role message through a shared listener under its rendered grant, with no violation, and ends its start, naming its inbox prefix, under a grant without it; natsgrant's rows of the `$JS.API.` reaches run on the clustered hub's nats-server 2.15.4 (testnats.HubImage), which refuses them; a role message of the edge reaches no holder of another project's role; and the relay socket's rows, most of the time, run two edge listeners and the real broker with 30 s tokens, and carry frames and receipts, refuse other sessions' subjects, and close the socket at a token's expiry, a revoke, a Reset, a person's removal, a changed answer and an unreachable broker.
Each package runs only the tests its tag adds: `-tags natslive ./pkg` would re-run the package's untagged tests, which its ordinary targets already run, so each package's natslive target is a `go_tagged_test` (bazel/go/defs.bzl), whose wrapper runs `//tools/bazelci/cmd/tagged-tests` over the package's test files when the test runs and hands the inner test the names it reads off the source (`tools/bazelci/cmd/tagged-tests/tagged.go#TaggedFilter`), and no test name is spelled here.
A package with no test of the bare tag, or a file whose constraint names the tag in any other shape, fails the target, so it never runs a filter that matches every test.

## What the requests query comparisons read

`internal/cipher/requests`' `TestTheNewQueriesAnswerWhatTodaysAnswer` and `TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase` compare the head's reads with the change base's.
Both read the base's query definitions through `baselineReadQueries`, which evaluates `machine_read.go`, and `pending_page.go` where the base holds it, from `@cipher_requests_query_base` (`bazel/change_base.bzl`, declared in `MODULE.bazel`): the bytes those two files hold at the commit `LEGION_BASE_SHA` names.
`baselineReadQueries` fails the test when the run names no base, so neither test passes without it.

The package's large-corpus bounds, `TestReuseReadsWithinTheWholeCallAllowance` and `TestPendingPageAccountingStaysWithinApprovedBounds`, read no base.
Both build `hotReadFixture` in the test process on the target's own Postgres server (`BROKER_TEST_DATABASE_URL`).
`storetest.Open` copies the fixture's database from a template migrated by `Store.MigrateAll`, the method the broker's `migrate` command runs.
`storetest.BulkFixture` loads the fixture's history of a million grants, then runs `Store.MigrateAll` again and fails unless it reports the pending membership ready.
`newAccountingFixture` also fails on a server whose PostgreSQL major is not 18.

## Why the no-index comparison runs on a server of its own

`TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase` compares the shared blocks each changed read and its base counterpart read, on one warmed connection of their own.
It runs alone in `//packages/envoy/internal/cipher/requests:requests_read_comparison_test`, a part of `requests_test` that names its own Postgres server in `HOT_READS_COMPARISON_DATABASE_URL`, and `requests_test` skips it.
Beside the package's other tests, their work can make repeated runs of one statement on one connection read different blocks, so the comparison would read their load rather than the statement.
No other test reads the variable.
The comparison counts only on one major: the test reads `server_version_num` on both servers and fails before it builds its fixture when their majors differ.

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

## Accounting coverage within the target's deadline

`TestPendingPageAccountingStaysWithinApprovedBounds` calls `t.Parallel()` and retains the complete one-times matrix, its authoritative fixed-list comparison, physical guards and every one-times control.
The actual-process `TestCipherdPageAccountingProcess` owns the tenfold page-obstruction matrix and cross-scale candidate-key and visible-list comparison.
It also retains the dropped-membership-index causal control at both history scales.
The whole target must still finish within `requests_test`'s deadline of 3,600 seconds.
This allocation claims no runtime fit or physical preservation.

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
