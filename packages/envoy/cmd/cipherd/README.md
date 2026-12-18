# broker

The secrets broker: it enrolls agent sessions, decides their secret requests from each secret's
owner and tier tags or by a person's approval on its own approval page, where the person signs in
to the broker, records every request and decision, and releases granted values.
The broker's documentation, generated reference included, is the "Secrets Broker" section of the
docs site, built from `docs/site/src/content/docs/broker/`.

## Build

```sh
cd packages/envoy
go build -o envoy-broker ./cmd/cipherd
```

The Envoy image (`packages/envoy/docker/Dockerfile`) ships it as `envoy-broker`.

## Run

The broker takes no flags and reads its configuration from `BROKER_*` environment variables
(`internal/cipher/config/config.go`). It needs Postgres and the agent secrets in its secret store
(`BROKER_SECRETS_STORE`, one package of `internal/cipher/secretstore` for each store: AWS Secrets
Manager, Google Cloud Secret Manager under Application Default Credentials, or the memory store
for local runs and tests): every secret under `BROKER_SECRETS_PREFIX`, carrying `owner` and `tier`
(AWS tags, Secret Manager annotations, or the memory file's tags). On AWS and Google Cloud each is
encrypted with the agent-secrets key (`BROKER_SECRETS_KMS_KEY_ARN`, or
`BROKER_SECRETS_KMS_KEY_NAME`); the memory store has no key. On Secret Manager, a deployment
that moves its secrets to another prefix sets `BROKER_SECRETS_SECOND_PREFIX` to the other prefix of
the move while it runs: a grant whose request froze a source under that prefix, with the same
secret id after it and the same type, goes on releasing, and the release reads the value from the
secret under `BROKER_SECRETS_PREFIX` alone. Nothing else of the broker reads the second prefix, and
the broker refuses it under AWS Secrets Manager and when it equals or nests with
`BROKER_SECRETS_PREFIX`. The deployment sets it before the move, swaps the two at the move, rewrites
its live grants' frozen sources once no pod of the earlier setting serves, and removes it once none
is left under the old prefix (the operate page's "Moving the store to another prefix"). The memory
store reads it too, so that a local run or a test can rehearse a move. It also needs its own OpenID
Connect client, through which a person signs in to the approval page: `BROKER_SIGNIN_ISSUER`,
`BROKER_SIGNIN_CLIENT_ID`, `BROKER_SIGNIN_CLIENT_SECRET_FILE` and `BROKER_SIGNIN_DOMAIN` are all
required, and a broker missing any of them refuses to start, naming the missing ones.
`GET /signin/status` reports what that sign-in has done, for an operator or a production check.
The one broker that starts without them is one with `BROKER_SIGNIN=off`, which signs nobody in:
it serves no approval page and denies at once every request a person would have to approve,
while everything the policy grants at once is granted as ever.
The docs site's "Operating the broker" page
(`docs/site/src/content/docs/broker/operate.md`) gives a minimal production configuration and
everything the broker depends on, and its generated configuration reference lists every variable
with its default.

`envoy-broker` with no argument serves.
It takes five subcommands in place of serving; one of them, `envoy-broker versions`, is in the
operate page's "A migration recorded under another file".
`envoy-broker end-sessions <login>` ends every browser session that login holds on the approval
page and prints how many it ended;
it reads the same configuration, binds no listener and applies no migration.
`envoy-broker revoke-dispatch-signins` has the broker revoke every launcher credential whose
`dispatch_scopes` is not null itself, under its own actor, which ends the tokens each Dispatch
sign-in issued, and prints how many it revoked: step 3 of rolling `BROKER_DISPATCH_SIGNIN` back, in
the operate page's "What to run".
It reads no broker setting but `BROKER_DATABASE_URL`, signs in to the database as the broker does,
binds no listener and applies no migration.
`envoy-broker migrate` applies every pending database migration, in version order.
It reads only `BROKER_DATABASE_URL` and its existing database sign-in inputs, binds no listener,
and reads no serving settings.
Exit codes are 0 for success (including nothing pending), 1 for connection or migration failure,
and 2 for usage or configuration errors.
SIGINT and SIGTERM cancel the run.

New migration files take the UTC time of their creation as a 14-digit `YYYYMMDDHHMMSS` id;
the numbered files, whose series closed at `0063_oauth_refresh_tokens_redeemable.up.sql` (recorded once in
`migrationid`), keep their ids, names and identities.
The runner widens `broker_schema_migrations.version` to `bigint` in the short, boot-compatible
version-table transaction, without changing applied history.
Serving boot applies transactional migrations and builds the closed numbered set's concurrent
indexes, `0061` and `0062`, under `MixedMigration()` below.
It stops at the first pending timestamped file marked `-- pgmigrate:non-transactional` and leaves
that file and every later pending file for `migrate`.
It logs the first pending file rather than executing later files ahead of it.
Run `migrate` before rolling out a release with timestamped concurrent files.
That step also builds `0061` and `0062` when the database does not already record them; a fresh
serving boot builds those two itself before continuing to later transactional files.
Both runners use `pgmigrate.ExecNonTransactional` for concurrent indexes on an idle,
dedicated connection; neither holds boot key `8330001` across a build.
A failed build records no version; a retry removes its own invalid index before rebuilding it.
Explicit commands serialize before any version-table write on the canonical advisory registry's
`MigrationRunner()` session class, `hashtextextended('cipher-migration-runner:', 0)`.
Each attempt uses nonblocking `TryHold`, then waits on the runner's context-aware clock outside
PostgreSQL: a waiting command keeps no statement, transaction, snapshot or advisory waiter open.
The holder keeps that class through every concurrent build and version record.
For each pending closed numbered concurrent file, it acquires `MixedMigration()` second, the
deployed session-bigint class `mixed-migration`, key `8330002`, by the same idle `TryHold` polling.
It keeps that key through the file's check, build and version record, then acknowledges its unlock
before unrelated work.
Serving boot takes only `MixedMigration()`, only while a closed numbered file is pending, and
rechecks the recorded state under that key before building.
Each runner explicitly unlocks before resetting its dedicated connection.
An ambiguous acquisition or failed unlock discards that backend instead of returning it to the pool.
The deployed classes keep their exact keys and scopes in `internal/cipher/store/advisory`;
the storetest template still uses blocking `Hold` on the server's `postgres` database.

The explicit runner initializes pending memberships after every pending migration file commits.
It uses the same owned runner connection and command deadline, after releasing `MixedMigration()` and before whole-command cleanup.
Its source projection reads at most two request rows per record and rejects source multiplicity at reconciliation rather than selecting an arbitrary request.
Seed and backfill transactions change at most 1,000 anchors each.
Reconciliation reads pages of at most 25,000 rows within one read-only `REPEATABLE READ` snapshot.
It checks source coverage and active-entry equality before committing readiness.
Every page keeps the command's original cancellation and deadline.

Serving also opens one Store-owned work pool, capped at four connections, alongside its request
pool and dedicated LISTEN connection.
Grant-log reads use only the work pool; saturation or connection failure never borrows request
capacity.
Both pools keep the configured connection hooks and the 30-second idle-in-transaction default,
which a database-URL `idle_in_transaction_session_timeout` overrides.
The existing metrics endpoint exposes `broker_db_pool_max_connections{pool="request|work"}`
from the actual pool configurations.

One `pglisten.Hub` owns that dedicated LISTEN connection for both secret rereads and
request-decision hints.
Ending writers send `broker_request_decided` with each affected request id inside the
same transaction as their request, audit and event writes.
Judge hand-over sends a hint only when it clears a hold that is still active: the request is
pending and its `judge_until` is later than the database's `now()`.
A lapsed or terminal row's `judge_until` is still cleared, with no hint.
Adoption sends a hint only for pending requests whose resolved owner changes.
Rolled-back writes, zero-row changes, terminal rows and same-owner moves send no hint.
The request-id registry routes hints directly to its current subscribers, retaining
nothing for unknown ids and waking nobody on reconnect.

Secret rereads run on one ordered worker, not on the Hub's notification goroutine.
Queued hints for a secret coalesce in first-pending order; distinct names have no
dropping cap.
The worker preserves sender suppression and the refresh timeout.
On shutdown it starts none of the remaining queue, and the stop sequence waits for its
current reread before it closes the store, out of the same shutdown budget as the HTTP drain.
A budget that runs out first ends that wait with a warning, and the store closes under the
reread, so the stop stays bounded.
Boot still waits for the first successful LISTEN before its catch-up load and bind,
with the existing timeout when the database does not answer.
The held HTTP status route registers before its first authoritative request-row read.
Each hint rereads visibility, resolved ownership and response fields in one request-row
snapshot; it does not fetch secret decisions or make a second terminal probe.
Lost hints fall back every five seconds, with timers cut to the exact judge-hold lapse
and the HTTP arrival plus its requested wait.
The database clock remains authoritative for `judge_deciding` and the approval URL.
A judge deadline schedules a reread, not a local decision that the judge's hold ended.
A judge boundary crossed during a status read prompts an authoritative reread without
waiting for the five-second fallback.
The cancellation/error grace remains half a second after that held deadline.
A wait of W uses at most `floor(W/5s)+2` request-row statements, including its initial
visibility snapshot and final answer; an enrollment-only owner read is not one.

The opt-in `heldreadsprocess` build adds `TestCipherdHeldReadProcess`, the executable-process counterpart of the existing in-process held-read tests.
It runs the authenticated writer matrix against separate, receiver-pinned compiled brokers on an owned disposable PostgreSQL database.
Its database-wire observer records actual request-row executions, committed notification payloads and pre-COMMIT visibility without a serving test API.
Each writer has an attributable database observer; boot-sweep writers finish startup at a causal sweep gate before the measured held requests begin.
No-change and rollback rows check the original held deadline, terminal rows check an immediate coherent response, and caller cancellation checks the receiver's existing cancellation metric and absence of later reads.
Each complete GET is checked against its final successful actual Status snapshot, including the database judge bit and derived approval URL, rather than a later `now()` or the public bit itself.
The wire observer retains only UUID, state, record ID, judge bit and exact judge deadline from the recognized Status result, including cached prepared and text/binary Bind formats.
Stored atomicity comparisons keep stable request fields and audit/event counts, not a time-dependent recomputed judge bit.
For lapse and active-hold timing, a separate direct read-only PostgreSQL sampler brackets the client's recorded complete-body endpoint with monotonic Go send/return readings and database values.
It checks the staging server's identity and the clock series' ordering, microsecond precision and stated rate assumption; unresolved bounds are `UNKNOWN`.
The original `answer.At`, not later inspection or a new clock query, must prove the one-second lapse grace and active hold, with conservative first/next fallback geometry and actual held-then-unheld snapshot bits.
The receiver's secret-worker case holds an acknowledged operation at the existing AWS SDK HTTP stand while measuring the same one-second held-response bound.
`packages/envoy/scripts/README.md`, “Actual-process held-read driver”, gives the separate build/run inputs, the complete row contract and the three private exact-candidate controls.
The fake-clock scheduling tests remain unchanged; moving a local clock is not evidence that a database judge hold lapsed.
The driver cancels through the session-signed `POST /v1/requests/{id}/cancel` route and treats launcher `DELETE /v1/enrollments/{id}` as a completed bodyless `204`.
Resolved-person fixtures obtain a real approved machine-login credential before enrolling their sessions; SQL changes only the carried predecessor's pod identity shape.
Boot sweep gates hold the selector's Bind before PostgreSQL fixes its portal snapshot, so the first released sweep observes the staged lease and carry facts.

The opt-in `hotreadsprocess` driver exercises pending traversal and head/baseline compatibility through actual broker and Dispatch processes.
It reuses `dev-stack.sh`, canonical signed-request helpers and the existing 251-row signed-in browser proof.
`packages/envoy/scripts/README.md` documents its external build-only/run-only inputs, retained private controls and safe evidence.
The ordinary broker and baseline peer leave both project-access settings unset, matching production.
Only the extra hidden-candidate and provider-refusal rows configure actual broker processes with the existing HTTP visibility stand-in, because no released Dispatch serves those access APIs.
That provider supplies synthetic access facts, not pending responses.
It changes no serving setting, query or paging contract.

### Page-accounting process driver

The `hotreadsprocess` build also adds `TestCipherdPageAccountingProcess`.
It uses the supplied-binary `dev-stack.sh` stack, real Dispatch and disposable PostgreSQL 18.
Build mode retains the exact sources, binaries and separate causal controls; run mode never invokes a compiler.
All credentials and signed bodies are synthetic.
The private capture directory contains complete SQL, parameter OIDs, format vectors, NULL bytes, result rows and EXPLAIN envelopes.
Do not publish that directory as ordinary broker logs.

From `packages/envoy`, with absolute paths:

```sh
go test -tags=hotreadsprocess -c -o "$TMPDIR/page-accounting-bootstrap.test" ./cmd/cipherd
PAGE_ACCOUNTING_ACTION=build PAGE_ACCOUNTING_SOURCE_ROOT="$SOURCE_ROOT" \
  PAGE_ACCOUNTING_CAPTURE="$OUT/build" \
  "$TMPDIR/page-accounting-bootstrap.test" -test.run '^TestCipherdPageAccountingProcess$' -test.timeout=2h -test.v
PAGE_ACCOUNTING_ACTION=run PAGE_ACCOUNTING_LABEL=head PAGE_ACCOUNTING_SOURCE_ROOT="$SOURCE_ROOT" \
  PAGE_ACCOUNTING_INPUTS="$OUT/build/head" PAGE_ACCOUNTING_CAPTURE="$OUT/head" \
  PAGE_ACCOUNTING_POSTGRES_URL="$DISPOSABLE_POSTGRES_URL" \
  PAGE_ACCOUNTING_MEMBERSHIP_MIGRATE_REF="$MEMBERSHIP_OUT/head/evidence.jsonl" \
  "$OUT/build/head/bin/driver" -test.run '^TestCipherdPageAccountingProcess$' -test.timeout=12h -test.v
```

The default corpus retains one million grants, at least 10,000 enrollments, 602 body inputs and four real-writer controls.
The same run grows irrelevant history and other-approver records tenfold without changing selected identities or keys.
The driver retains each traversal's existing independent oracle candidate-key and visible lists, then compares tenfold with one-times after the first physical-state matrix.
This comparison adds no oracle read, warmup or source write to the ordinary measured arm.
The `selected_stream_fixed` evidence field is the result of that comparison; the epoch witness is not compared across scales because tenfold adds launcher history.
The ordinary CI accounting test retains its complete one-times matrix, fixed-list authoritative-answer comparison and controls, with a leading `t.Parallel()`.
Only the duplicated tenfold expansion leaves that CI test; this process proof retains both scales.
`PAGE_ACCOUNTING_SCALE=smoke` uses smaller history and body fixtures and reports `SMOKE_PASS`, never a full result.
The 1,000-hidden-record traversal remains in smoke mode.
Each traversal is compared with the in-process `Machine.PendingForApprover` complete reader on the same database, in the route's own entry form (`api.PendingEntries`), because the broker refuses an unmarked list over 100 candidates.
Each HTTP page has its own completed nonce-bounded `pgrelay.StartCapture` window.
The driver replays the captured SQL and losslessly decoded bindings through the shared `explaintest.ExplainEnvelopeIn` helper with TEXT serialization.
Forced custom, forced generic, fresh default and warmed default plans are retained separately, before explicit vacuum and after it.
Every call must use one selection batch, at most one loading statement and one read-only REPEATABLE READ snapshot.
The bounds are `C <= 101`, `S < 457`, `H <= 44*C` and `T = S + H <= 4,900`; zero candidates execute no loading SQL.
Hidden and unverifiable candidates count once in `C`.
The evidence retains each traversal's call count and uncapped total, including `hidden_1000_then_one_visible_traversal`.
Each response must finish before the route's four-second deadline.
The tenfold response-time distribution has a two-second p99 target, not a two-second per-call cap.

Primary and anyone-queue accounting use separate paired epochs on fresh file-copy databases from the same pristine source.
Each peer completes its boot sweep and commits a visible serving-clock beat before staging restores the original fixture lease timestamps.
Before the first peer-visible staging write, the setup handoff registers cleanup and deferred `SIGCONT`, stops only its owned peer PID, and checks every thread twice.
The existing relay ledger must be settled, issue-free and idle with no unanswered execution; observer-only `pg_stat_activity` checks must account for every peer backend and show idle sessions with no transaction.
Setup nonce markers enclose staging, its commit, guard acquisition and independent coverage of both expiry target sets, with zero peer client frames between the markers.
Evidence and physical-state writes follow the locks.
The peer resumes before any measured page, page nonce window, replay or VACUUM.
The handoff then requires a committed post-resume serving beat, no new outage give-back log line and no lease drift.
The give-back window starts at the stopped peer's positive quiescence, before the first setup marker, and ends at that beat; its baseline, final and new counts are retained.
A boot give-back the peer already logged for the copied serving row precedes staging, which restores the intended leases, so it stays in the baseline; this is not a claim that the peer never gave time back.
The actual pause plus a sixty-second sweep interval must remain strictly below the serving row's `not_serving_after`; a slow setup fails rather than compensating for elapsed time.
Any handoff failure releases the guards, resumes the peer and refuses measurement without publishing an epoch.
Only obsolete cancelled events on agent-secret records revived as pending are removed; terminal records and interleaved launcher boot-expiry events remain.
Every filter and page runs before any explicit vacuum, then after vacuum of those same guarded rows, with no logical population writes in between.
Normal serving beats continue during measurement; only the bounded setup handoff pauses the peer.
The original future judge, deadline and lease windows must cover the finite sixty-minute observer epoch, or the run fails without rebasing any timestamp.
That observer choice does not establish that an unmeasured one-times or tenfold epoch fits.
At initial corpus creation only, `corpus-horizons.json` retains the five-row old/new horizon manifest, source timestamp ordering, derived anchor intervals and earliest future window.
The cancelled row and three future unverifiable launcher rows use twelve-hour horizons; the held row's eleven-hour judge horizon must precede its twelve-hour deadline.
The immutable launcher records receive their final expiry in the initial `INSERT`; none of those records is updated or replaced.
The manifest's `before` and `after` source values and anchors are actual reads, with the launcher expiry already final in both.
Its separate `launcher_old_recipe_intent` records the old one-hour expression and the intended expiry from the insertion's `now()`, recovered from the observed `created_at = now() + interval '1 second'`; it is not a former stored value.
Both sides of a credited comparison must use this same creation recipe, unless the five rows are shown to lie outside every credited range.
This horizon delta is separate from `BulkFixture`; matching logical classifications alone earns no lower-selection credit or fixture-preservation claim.
Independent request, event, dismissal, anchor revision/computed-state and full enrollment-cohort digests are checked before and after every timed page, outside both the timer and the nonce window.
Guards are released before peer shutdown, writer comparisons, exact-boundary cases and native sweeps.
A released peer may commit real expiry work, so its database is never reused for another accounting configuration.

Every head run first invokes `TestPageAccountingEpochControls` through the retained driver and refuses to load the large corpus if that control fails.
It stops a fresh-beat peer past a real sixty-second tick for at least 62 seconds, acquires both guards before resuming, and proves the resumed peer's request expiry starts after the second setup marker and queues behind the guard while actual page walks proceed.
It exercises both native expiry paths and another normal serving beat, then checks committed updated rows and new launcher-expiry event IDs after guard release, retaining the actual SQL and command tags.
The native request-expiry CTE ends in a `SELECT`, so its wire command tag is `SELECT n`; the evidence records that tag and the returned updated-row count, not a fabricated `UPDATE n`.
Native launcher expiry must return `INSERT 0 k` with `k >= 1`; SQLSTATEs 23505, 55P03 and 57014 fail the control.
It compares guarded and guard-less copies of the same small real-writer population, retaining raw vacuum notices, physical state and complete page EXPLAIN envelopes, including buffers and Heap Fetches.
It also checks both incomplete guard target subsets, state and enrollment drift, invalid clock/lease windows, guard cancellation cleanup and old commit-to-lock expiry drift even when the live oracle and page agree.
Before either native expiry actor opens a relay connection, the actual `page-accounting-reader` backend's expiry is witnessed blocked behind the guard by PID, application name, blocking chain and `Lock` wait.
Quiescence must refuse that exact blocked execution; the evidence keeps its culprit PID and execution.
The cancellation-while-stopped control covers only the pause's stop and its context-cancellation resumption, not the handoff's own refusal path.
The complete control inventory exceeds the issue pod's three-minute rule and runs on the external worker without dropping cases.
Neither a control pass nor guarded accounting proves unrestricted sweep concurrency, physical preservation of an earlier fixture recipe, or full M3 success.
The standalone external-worker invocation uses the existing built broker and driver:

```sh
AUDIT_BINARIES="$OUT/build/head/bin" \
  BROKER_TEST_DATABASE_URL="$DISPOSABLE_POSTGRES_URL" \
  PAGE_ACCOUNTING_GUARD_CAPTURE="$OUT/epoch-controls" \
  "$OUT/build/head/bin/driver" -test.run '^TestPageAccountingEpochControls$' \
  -test.count=1 -test.parallel=1 -test.timeout=10m -test.v
```

The writer comparisons reuse the inventoried native operations of the membership driver.
Exact judge/deadline rows use the existing test-database comparison-clock pattern on the actual broker connection.
They compare all filters immediately before, exactly at and immediately after each boundary, without a sweep, then after a native sweep.
The `membership_migrate_ref` row requires fresh passing same-head M4 evidence for concurrent old/new writers, rollback, activation and concurrent-index validity, with both `Candidate` and `Parent` matching the accounting manifest.
Neither a unit test, smoke result nor synthetic observer-publication probe supplies that native M4 reference or a passing control artifact.

Run each retained control with its own label, inputs and fresh capture directory:
`history_scan`, `per_id_loading`, `drop_loading_from_total`, `multiply_denominator`,
`second_visible_lookahead`, `second_selection_batch`, `empty_cursor_on_short_page`,
`delete_overdue_membership_on_dismiss`, `delay_interval_until_sweep`,
`disable_old_writer_trigger`, `stale_backfill_resurrect`, `changed_tenfold_stream`
and `dropped_membership_indexes`.
The last two reuse the head executables and run both full history scales on their own disposable databases.
At tenfold only, `changed_tenfold_stream` adds one distinct eligible record for `alice@example.com` through `storetest.BulkFixture`.
The real independent oracle must observe exactly that addition in the no-state, pending and combined lists, with every other compared list unchanged.
The computed `selected_stream_fixed=false` must then fail exactly `cross_scale_fixed_list`; setup or unrelated failures cannot catch the control.
`dropped_membership_indexes` drops the four active membership-family indexes on each scale's primary copy.
Its actual broker expired page must retain all 101 independently expected candidate keys, the visible payload and exact cursor.
Selection must fail its budget in custom, generic, fresh default and warmed default plans, before and after explicit vacuum, at both scales.
Every mutation, page-equality and per-mode failure observation is required; missing or wrong causal evidence cannot catch either control.
Only `control=CAUGHT` with exactly the declared failure reason is a caught control.
Setup failures and unrelated failures report `UNKNOWN`.
Fast local checks of the numeric and real-wire trace validators are:

```sh
BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  go test -tags=hotreadsprocess ./cmd/cipherd \
  -run '^TestPageAccounting(Evidence|Trace)Controls$' -count=1 -parallel=1 -timeout=85s -v
go test -tags=hotreadsprocess ./cmd/cipherd \
  -run '^TestPageAccounting(CrossScaleLists|CrossScaleEvidence|AddedRecordCause|ScaleControlCauses)$' -count=1 -parallel=1 -timeout=85s -v
```

### Membership initialization process driver

The `hotreadsprocess` build also adds `TestCipherdMembershipMigrateProcess`.
Run it by name on the external disposable PostgreSQL worker, never in an issue pod.
It uses the existing compiled-broker lifecycle, synthetic issuer, signed-request helpers,
source-copy builder and file-copy database clones.
Its PostgreSQL observer gates actual Bind messages before the server fixes a snapshot.
The private observer records statement classes and fingerprints, backend PIDs, SQLSTATEs,
the cursors of all three reconciliation loops and validated opaque record/request IDs from
recognized native source-write Binds.
It publishes no SQL text, arbitrary Bind values, request bodies or authentication traffic;
exact SQL and selector arguments remain private in memory.
Unrecognized statements and failed identity decodes publish no source ID.
It labels each statement with the isolation level and access mode its transaction's `BEGIN`
named, and clears the label at `COMMIT` or `ROLLBACK`.
A bare `BEGIN` is labelled `default`, since the observer does not read the session default.

Build and run from `packages/envoy`, with every path absolute and under `TMPDIR`:

```sh
go test -tags=hotreadsprocess -c -o "$TMPDIR/membership-bootstrap.test" ./cmd/cipherd
MEMBERSHIP_ACTION=build MEMBERSHIP_SOURCE_ROOT="$SOURCE_ROOT" MEMBERSHIP_CAPTURE="$OUT/build" \
  "$TMPDIR/membership-bootstrap.test" -test.run '^TestCipherdMembershipMigrateProcess$' -test.timeout=2h -test.v
MEMBERSHIP_ACTION=run MEMBERSHIP_LABEL=head MEMBERSHIP_SOURCE_ROOT="$SOURCE_ROOT" \
  MEMBERSHIP_INPUTS="$OUT/build/head" MEMBERSHIP_CAPTURE="$OUT/head" \
  MEMBERSHIP_POSTGRES_URL="$DISPOSABLE_POSTGRES_URL" \
  "$OUT/build/head/bin/driver" -test.run '^TestCipherdMembershipMigrateProcess$' -test.timeout=12h -test.v
```

`BASELINE_SHA` selects the locally available pre-membership compatible release through
`internal/testbaseline.Commit`.
Build mode retains each exact candidate/control source tree, build command, source digest
and executable digest in its private `manifest.json`.
Run mode verifies those inputs and never builds a missing program.
The head starts with a fresh serving-boot case before any template, throughput preflight or explicit migrate of this run.
That case creates an empty owned database, starts the retained head serving binary, and reads its committed schema and exact migration prefix while the first timestamped concurrent-index file above the canonical numbered closing is still pending.
Both membership relations and the incomplete current marker must exist.
The wire history permits only exact canonical closed-numbered concurrent builds and must show no timestamped concurrent build.
The catalogs must show no membership secondary indexes, membership rows, generation progress or membership trigger installation at boot, including after the source fixture is populated.
The case first checks the empty database, then creates the canonical signed request through the serving broker and uses `storetest.ClonePendingRecords` to reach 251 records on its enrollment.
All 251 stay pending; the expired-only filter and the other approver have no authoritative row.
For every supported filter and both approvers, unmarked and explicit pre-readiness calls must be refused `503 PENDING_GENERATION_NOT_READY` with `Retry-After` and no `pending` or `next_after` member.
Each such call must send the read-only guarded selection, its empty row and its commit alone: no legacy complete statement, probe, envelope, candidate or loading statement.
The case explains each exact captured selector with its three bindings and requires zero executed active-entry scans.
Every refused call must emit its generation WARN and increment that generation's metric.
The actual explicit migrate then runs with the ordinary size-one pool and owned-runner, migration-identity, readback, reconciliation and index checks.
The same still-running serving PID must answer bounded pages and exact cursors for every filter, equal to the in-process complete reader on the same database and to the authoritative order, including empty terminal answers, without another refusal WARN or metric increment.
Its unmarked call over ada's 251 visible records must be refused `409 PENDING_PAGING_REQUIRED` after one bounded batch of 101 candidates and no load.

For the bounded actual-process fresh-boot component alone, use the same retained head or one fresh-boot control:

```sh
MEMBERSHIP_ACTION=run MEMBERSHIP_LABEL=head MEMBERSHIP_SOURCE_ROOT="$SOURCE_ROOT" \
  MEMBERSHIP_INPUTS="$OUT/build/head" MEMBERSHIP_CAPTURE="$OUT/fresh-boot-component" \
  MEMBERSHIP_POSTGRES_URL="$DISPOSABLE_POSTGRES_URL" \
  "$OUT/build/head/bin/driver" -test.run '^TestCipherdMembershipFreshBootProcess$' -test.timeout=45m -test.v
```

`TestCipherdMembershipFreshBootProcess` calls the same fresh-boot implementation as the canonical M4 entrypoint.
It accepts only `head` and the three fresh-boot controls, and never builds inputs.
Its identity and `component-summary` carry `scope=fresh-boot-component-only`; it emits no whole-M4 `summary` row.
The canonical wrapper and M3 reference reader therefore cannot accept it as whole-M4 evidence.
It closes no deployment, history-scale, deadline or other whole-M4 row.

Each scale is built once as a pre-change database and cloned for its disposable scenarios.
The initial one-times run records seed, backfill and reconciliation throughput.
A tenfold reconciliation projection outside the 1,800-second whole-command allowance stops
the matrix and retains that measurement.
Each timed invocation records its start before the actual `broker migrate` process starts.
Its timer targets that start plus 1,800 seconds, so process-start overhead spends the same budget; no phase resets it.
Each positive scale permits at most two actual migrate invocations, including the first.
Only exit 1 at the first invocation's original deadline, with recorded timer firing, delivered SIGTERM, valid cancellation/readback and increased committed progress, permits the second.
The driver compares committed cursor, flags, counts and physical anchor/computed-row counts with its pre-invocation snapshot, rejecting generation changes or regressions.
An absent pre-change schema is recorded as absent; once created, the same generation must continue across both invocations.
Early failures, failed signals, malformed reports and no progress get no second invocation.
Each attempt and its before/after progress are retained separately before another invocation starts.
The final invocation must itself exit 0, reconcile and report ready within its own original end; the driver's later index and list checks must pass, and their time is recorded, not bounded.
Durations are never added into a passing duration, and a second failure never permits a third invocation.
An exhausted cap remains failed or incomplete evidence, not a proposal to retry until success.
Each scale also records `relations` beside `derived_bytes` for `pending_memberships`, `pending_membership_entries` and `pending_membership_generations`.
Each relation reports heap, index and total bytes, exact row counts, live/dead tuple statistics, `relpages` and `relallvisible`.
Both membership relations must have rows and nonzero index/total storage, and active entries cannot outnumber anchors.
These source bounds grant no larger proof envelope: the complete inventory still requires separate finite admission before a native run.
The four unfinished-phase cases each spend that full allowance, and each requires its own
`failing_stage`: `seed`, `cutover`, `backfill` or `reconciliation`.
Deadline gates override only `idle_in_transaction_session_timeout=0`, so an idle
backend cannot masquerade as a command timeout.
The contention case holds the cutover stage marker's transaction at the observer while a
real source writer holds `credential_request_dismissals`, and releases it 150 seconds
before the original end.
That transaction then commits, so its wait spends none of the run's shared 180-second
lock-retry budget.
The NOWAIT refusals and pauses after it would spend that budget in about 174 seconds,
so the original 1,800-second timer ends the command first.
The row records the hold, the release and the first and last refusals, and requires at
least two SQLSTATE `55P03` refusals on the runner's backend, the first no earlier than
150 seconds before the original end.
An early process exit is `UNKNOWN`; durations end when the process exits, not when
the driver later reads its result.
Head recovery from either checkpoint and from each deadline interruption preserves the generation and cannot regress seeded or backfilled counts, or clear a completed seed flag.
The evidence records this comparison as `recovery_monotone`.

`reconciliation/restarts-from-beginning` checks the interrupted anchor scan and the clean post-repair run.
The clean run must start `reconcile_anchors` at the empty cursor and execute all three loops: `reconcile_anchors`, `reconcile_sources` and `reconcile_entries`, with each count retained in evidence.
Three further rows use separate, initialized disposable clones: `reconciliation/refuses-active-missing`, `reconciliation/refuses-active-extra-empty` and `reconciliation/refuses-active-stale-intervals`.
They respectively remove a live pending record's active entry, add an all-null entry for an empty anchor, and clear a live active entry's pending interval, without changing the anchor.
Each control clears the current generation's ready flag before the native rerun, enabling reconciliation while the computed anchors and installed maintenance prevent backfill from repairing the staged entry.
These cases do not show that an already-ready fast path revalidates active entries.
Each violation must remain through a native nonzero migrate refusal at `failing_stage=reconciliation`, with readiness false.
Repairing the entry must then allow native completion and equal authoritative lists.

The size-one row requires one backend, whose PID the observer reads from BackendKeyData
and `pg_stat_activity` confirms, to run the migration-runner lock, every version record,
the active-maintenance install, the seed trigger and batches, the full-tracking cutover,
backfill, all three reconciliation loops, the readiness commit and the unlock.
They must run in that order, with the active install after the last migration file's
commit and every reconciliation page inside one `REPEATABLE READ`, read-only transaction
that commits.
The second-pool-acquisition control observes the same live owned backend without phase
progress for five seconds after independent readback confirms that every file committed,
not five seconds from process start or an uncommitted version-record Bind.

The row inventory is `membershipRows`, and its source-writer inventory is
`membershipWriterRows`, in `membership_process_test.go`.
Each run appends payload-free observations and a terminal summary to `evidence.jsonl`.
Missing rows, setup failures, unrelated errors and failed teardown classify the run as
`UNKNOWN`, not a passing assertion or a caught causal control.

For the original fourteen controls and the two active-maintenance controls, exact equality with the registered failed-row set is
necessary but does not establish the cause.
Each failed row must also pass its call site's intended-cause gate.
A generic failed row, an observation/query failure, missing data, an invalid native report
or a failed recovery cannot supply that qualification.
Those control outcomes remain `UNKNOWN`/`UNJUDGED`; head assertions still report ordinary
`FAIL` when their original predicates fail.
The fresh-boot and historical gates keep their separate contracts.

| Legacy label | Independent observation required before its failed rows can qualify |
| --- | --- |
| `early-checkpoint` | The second seed gate retains the committed 1,000-row cursor/count, a successful anchor count below it, the interrupted seed failure, and a coherent recovery result rather than a query or recovery error. |
| `early-ready` | The interrupted reconciliation already has committed readiness without reconciliation; a coherent ready fast path skips restarted reconciliation and leaves the staged corrupt interval or multiple source requests in place for the corresponding row. |
| `stale-backfill` | The newer source writer commits before the held update, then an unconditional record-scoped legacy oracle reads the resulting source/anchor mismatch and reconciliation refuses it. |
| `missing-old-trigger` | Each actual image completes its 100 native request/cancel pairs; successful before/after source and anchor reads identify missing active membership or revision advancement on those records. |
| `second-pool-acquisition` | All file identities are committed, one idle live runner remains owned throughout the full five-second window, and neither initialization statements nor committed phase progress occur. |
| `boot-backfill` | A coherent head preparation leaves backfill incomplete; the serving start itself issues backfill and all reconciliation loops, advances the same generation and commits completion. |
| `ignored-cancellation` | SIGTERM and gate release precede observed runner work; the process completes despite cancellation or remains live through ten seconds with committed progress before the owned forced stop. |
| `early-seed-trigger` | The enabled seed trigger is identified before phase/grants; the restricted native INSERT receives `42501` without its source record committing, and the seed trigger remains visible at the pre-phase boundary. |
| `long-source-lock` | Samples inside delayed native writes link the exact target record/request's current wire statement and backend PID to the migrate PID's granted source-relation lock during genuine backfill; committed source results and enough distinct attributed slow operations cross the unchanged p95 0.5-second or p99 2-second bound. |
| `waiting-backfill` | The actual backfill PID waits behind the known two-anchor source-holder PID, with two uncomputed anchors, the expected interrupted backfill report and no unrelated native error or deadlock. |
| `explicit-unready-page` | Independent unready state accompanies a successful explicit page instead of the `503 PENDING_GENERATION_NOT_READY` refusal, after a selection that executed an active-entry scan or produced candidates or a load; no legacy statement, no WARN and no metric increment. |
| `silent-fallback` | The `503 PENDING_GENERATION_NOT_READY` refusal with `Retry-After` stands, with its guarded empty selection, no candidate, load, legacy statement or active-entry scan, and the expected generation metric increments exactly once, but the WARN alone is absent. |
| `false-success` | At the original 1,800-second seed deadline, exit zero contradicts the native seed error and structurally valid incomplete/unready seven-field report; head recovery completes. |
| `phase-local-deadline-reset` | The retained preparatory hold precedes phase entry; after the original end and signal, attributed native work continues and commits progress through the unchanged grace, or finishes late, before a successful head recovery. |
| `early-active-trigger` | `compatibility/active-maintenance-after-grants` observes actual restricted TCP INSERT and event UPDATE failures with `42501`, no active-entry rights and complete source/anchor rollback before the later grant commits; after the grant both writes and the native migrate complete. |
| `first-cutover-only` | `compatibility/already-tracking-active-maintenance` observes inherited tracking, intact computed anchors and the native active-entry reconciliation refusal without an active trigger; separate already-ready missing/disabled-trigger runs skip restoration, preserve all data/progress and succeed natively, while head repairs restore the trigger without changing those snapshots. |

The trust boundary is the retained native process identity, wire history and independent
database observations, not a failed boolean or the control label.
The shared seven-field report parser checks structure separately from exit/completion
consistency: false success, premature readiness, no phase entry and an owned forced stop
have different expected output contracts.
The source oracle reuses the legacy predicates; absent rows and failed reads remain
distinct from a successfully observed stale anchor.
Writer brokers use that same proxy, with their ordinary pools and settings unchanged.
A pool's application name alone cannot identify an HTTP operation's backend.
Source-lock observations must match the current recognized source-write statement, its
validated target ID and its backend while the operation runs, then the independently read
committed source result.
Missing or ambiguous provenance remains `UNKNOWN`; an unrelated background writer cannot
qualify a delayed operation.

`source_write_latency_and_lock_waits_during_backfill` measures both writer images on the one-times clone; its `/tenfold` row repeats the measurement on the tenfold clone.
The original latency bounds and source-lock attribution apply at both scales.
Selected latency rows also require each image's source attribution, successful source and anchor reads, and valid computed anchors with the expected states and advancing revisions.
For those selected rows, outside the latency windows, each successful create must leave its record's active entry present and its successful cancel must remove that entry while keeping the anchor.
These committed per-record transitions supply `active_inserts` and `active_deletes`; every counted create/cancel pair must have both, and the operation count alone supplies neither.
Completion also needs both statistics reads to succeed with readings of both relations, no more active entries than anchors in either reading, and at least one new anchor for each pair.
The `churn` evidence retains those transitions, both relations' exact before/after row counts and their asynchronous insert/update/delete/live/dead tuple statistics and deltas.
Those statistics include backfill and are not per-writer counts: a baseline can see committed rows whose counts are not yet published, and a later backend exit can publish work committed before it.
The driver requests the next statistics flush on its reading `db` connection, not the separate lock observer.
That request does not flush the writers, so `diagnostic_statistics_match` is evidence only and never a completion gate.
An unselected contextual latency row keeps its original overlap, migrate, list and latency predicate, query-error rejection and causal rules.
It still emits its result, but the added image/churn requirements and churn-only queries do not apply.
The shared metric fetch/parser preserves existing callers' label-text keys and absent-target
behavior.
Legacy absence evidence additionally requires a successful complete text exposition with
the target counter's own HELP/TYPE declarations, valid samples and no duplicate target samples; empty or
arbitrary HTTP content is not evidence that a metric was absent.
Focused semantic regressions drive these distinctions through the same evidence writer
and terminal judgment, including generic failed-row matches, malformed/incomplete reports,
query errors, wrong ownership, unrelated slowness and failed metric observations.
They do not establish any native legacy-control, whole-M4 or deployment result.

The current serving identity remains the schema owner before the identity split.
Each compatibility writer class executes its source INSERT/UPDATE statements over
an independently authenticated restricted login, with only its inventoried grants.
Its source grants are SELECT and INSERT on `credential_requests`, `requests`,
`credential_request_events` and `credential_request_dismissals`, UPDATE on `requests`,
and USAGE on the sequence behind `credential_request_events.id`.
The event INSERTs leave `id` to its serial default, whose `nextval` needs USAGE or UPDATE
on that sequence; USAGE is the smaller right, since UPDATE also allows `setval`.
`membershipRestrictedRole` finds the sequence with `pg_get_serial_sequence`, never by a
guessed name, and requires it in the table's schema with the table's owner.
It grants no other sequence right and nothing to PUBLIC, and the membership masks that
`anchor_rights_exact` reads stay as they were.
The separate `psql` refusal check supplies TCP connection settings through libpq
environment variables, never a credential-bearing argument or `SET ROLE`.
It runs `psql` with `VERBOSITY=sqlstate`, which prints each server error and notice as its
severity and SQLSTATE alone, and takes a refusal's code only from the first `ERROR` line on
stderr, the error `ON_ERROR_STOP` ended the script at, when that code is `42501`, `40001`,
`40P01`, `55P03` or `23505`; it discards stdout and keeps psql's exit as it returned it.
It scans stderr bytes directly and retains only the matching canonical SQLSTATE literal.
Maintenance operations retain the existing owner actor rather than granting DDL to that login.
The combined `migration_0026_0033_and_maintenance_sql` writer row runs both 0033 dismissal
INSERTs on fresh, undismissed expired source rows, each changing at least one row, and
exercises nonempty request, event and dismissal maintenance paths.
For 0026 its evidence names `history/migration_0026`: 0026 never runs after the cutover,
since the kind check it narrows refuses every `vm` row it retires.

`rights/<iso>/compatibility-active-delete-control` runs once for each isolation default, after `anchor_rights_exact` and `rights/compatibility-anchor-update-control` where those run.
It is not a `membershipWriterRows` row, so neither the writer classes nor M3's page-accounting reuse of `writerClass` runs it.
`membershipRaceRecord` makes one pending `agent_secret` request on an existing enrollment.
The control stops as `UNKNOWN` before any attempt unless that record has one source, one linked request, a computed anchor with at least one non-null interval and an active entry.
The driver then revokes only DELETE on `pending_membership_entries` from the restricted login.
`anchor_rights_exact`'s reading must differ from the inventory in that one privilege alone, so every other inventoried right is held and anchor DELETE and generation-marker writes stay absent.
The login must also hold the source SELECTs and the request UPDATE that the ending uses.
The login sends one `psql` script over TCP: in one transaction, a guard on `current_user`, a non-null `inet_client_addr()` and the `transaction_isolation` the isolation default names, then the request's real `UPDATE` to `denied`.
That attempt must end with psql exit 3 and SQLSTATE `42501` from the first `ERROR` line.
A failed guard stops the script with an unlisted SQLSTATE, so it cannot stand for the refusal.
The record's source, requests, events, dismissal, anchor, active entry and current generation row must then read as they did before, with the request still pending.
The driver grants the DELETE back at once; a deferred grant restores it if a failure stops the control first, so no later writer runs without it.
With exactly the inventory restored, the same script must exit 0 with no error.
The request is then denied, the anchor stays computed with a later revision and all three intervals null, and the active entry is gone.
The anchor must agree with a fresh derivation, and `membershipLists` must find every anchor, this record's included, agreeing with the legacy predicates and every active entry with its anchor.
A `42501` from any other missing right would also fail that restored ending, so only the missing DELETE passes the row.
Each snapshot read filters every relation on the record's own key, and the generation row on its primary key; it aggregates no whole table, so it stays small on the million-row history clone.
The snapshot stays in memory and leaves out the source body and code, the request reason and decision detail, and the event detail and credential id.
The evidence keeps only ids, rights and record readings, revisions, psql exits, SQLSTATEs and SHA-256 digests of the snapshots, never psql's stderr.
The row adds coverage to the existing rights inventory; it does not establish a full M4 pass.

`history/migration_0026` runs 0026 where it ran, on a disposable database of its own.
The retained source's real files through 0025 run there in one transaction, each recorded
after it runs under the identity the runner records.
That database then gets a live `vm` enrollment with a live grant, a pending request due an
hour ahead on the database's clock and linked to its immutable record, and a live `session`
enrollment as the control.
The label's own `bin/broker migrate` applies 0026, every later file and the membership
phase, as the login and under the 1,800-second end of every other migrate of the driver.
The row reads each of 0026's effects on its own: the retired `vm` enrollment, the revoked
grant, the cancelled request's decision fields, its cancelled event and both audit rows, each
with the broker as actor and 0026's reason, and the session's earlier fields unchanged.
It then requires every file recorded, a valid ready readback,
the eleven valid/ready canonical indexes on their required relations,
a computed anchor equal to its sources for every record, active entries exactly the nonempty
anchors, and the cancelled record's computed, empty anchor: that request is on no list, so
only its anchor shows that initialization reached it.
Its evidence keeps the sources and recorded file identities before and after the command,
never the signed body, and the command's PID, exit, duration and readback.
The collector keeps the migrate command's native errors separately from its seven
structured report fields; missing, duplicate or malformed report fields still invalidate
the readback, and an error cannot accompany a valid success.
For `historical-0026-omission`, the failed row earns `CAUGHT` only with native exit 1
within the same 1,800-second bound, valid seven-field readback and one reconciliation-stage
native error.
The report must show completed seeding, active tracking, no seeded or backfilled rows,
no uncomputed anchors, failed reconciliation with zero anchors and one source record,
and incomplete readiness at reconciliation.
Independent database reads must find that one source record, its absent cancelled-record
anchor, no other anchors and no active entries.
Every recorded-file, 0026-effect, audit, event, session-control and index check must still pass.
Reconciliation's diagnostic counts describe the failed snapshot, so they need not equal the
generation's last committed reconciliation counts.
A missing anchor is failed coverage, not a query error because its SELECT returned no row.
A predicate that returns SQL `NULL` also fails its assertion without becoming a query error.
Query failures, wrong stages or causes, additional errors and unrecognized output leave
the control `UNKNOWN`/`UNJUDGED`; native error wording is not the causal assertion.
Ordinary head assertion failures remain `FAIL`.
A valid exit-1 head failure remains `FAIL` when a joined native error adds continuation
lines; the evidence still records their unexpected-output count.
Unrecognized output cannot make a successful head pass, and invalid or missing structured
readback and query failures still leave the head `UNKNOWN`.

Build mode also retains separate `early-checkpoint`, `early-ready`, `stale-backfill`,
`missing-old-trigger`, `second-pool-acquisition`, `boot-backfill`, `ignored-cancellation`,
`early-seed-trigger`, `long-source-lock`, `waiting-backfill`, `explicit-unready-page`,
`silent-fallback`, `false-success`, `phase-local-deadline-reset`,
`historical-0026-omission`, `fresh-boot-delayed-marker`, `fresh-boot-extra-probe`,
`fresh-boot-cached-fallback`, `early-active-trigger` and `first-cutover-only` control inputs.
The three fresh-boot controls target separate required rows:

- `fresh-boot-delayed-marker` must fail `fresh-boot/schema-before-concurrent` because the current marker is absent while both relations, the version function and the exact boot prefix remain present.
  Its marker insert moves to a separate transactional file after the concurrent-index files and before the later grant file.
  The ordinary explicit migrate must still apply that file and complete initialization.
  No concurrent-index file gains another statement.

- `fresh-boot-extra-probe` must fail `fresh-boot/unready-trace` because a separate readiness SELECT appears inside the ordinary page transaction.
  Refusals, generation observability, explicit migrate and activation must still pass.

- `fresh-boot-cached-fallback` must fail `fresh-boot/same-process-activation`.
  After successful initialization on the same serving PID, the reads must still be refused `503 PENDING_GENERATION_NOT_READY`: the candidates get no load, no bounded page equals the complete reader, and refusal observability increases.
  A failed migrate, request, query, process identity or another cause is `UNKNOWN`, not this control's intended failure.

Fresh-boot row judgments require the exact independent cause before `finish` may classify a control as `CAUGHT`.
The original fourteen inputs, historical-0026 omission, three fresh-boot inputs and two independent active-maintenance inputs make twenty retained mutant inputs.
Registration, successful builds and focused regression tests are not native control coverage.

The active-maintenance history uses a small database of its own, booted through this label's retained serving binary.
It installs the same source-tracking split as the package test: generation 1 is ready, while the current incomplete generation inherits seed-install and tracking flags.
Its authenticated restricted writer holds anchor rights but no active-entry rights.
Actual source INSERT and terminal-event UPDATE execute before the pending files, while the final later-grant transaction is uncommitted, and after that transaction commits.
Head must leave active maintenance absent until those grants commit, then install it despite tracking already being active.
An early active trigger must instead produce `42501` and roll back the entire source/anchor snapshot in both pre-grant intervals.
The first-cutover-only mutation removes the phase active-maintenance install and runs it only inside the first tracking cutover.
The same history then requires that label's native reconciliation refusal for missing active entries, not an incidental setup error.
A separate head-initialized ready database tests missing and disabled active triggers; every rerun must preserve generations, anchors and active data while restoring the trigger.
Both controls require their exact causes through the shared causal judge; generic failed rows, readback errors, query failures and unrelated native errors remain `UNKNOWN`/`UNJUDGED`.

`compatibility/prior-ready-does-not-activate-incomplete` uses its own disposable copy of the tracking-split history, created through the retained head serving binary.
It adds 125 signed records and starts its own head broker, without changing the two active-maintenance rows' fixture or work sequence.
With generation 1 ready and generation 2 incomplete, it sends an explicit `GET /v1/pending?approver=ada@example.com&limit=100`.
The response must be HTTP 503 `PENDING_GENERATION_NOT_READY` with `Retry-After`, with neither `pending` nor `next_after` present.
It must log the build generation's unready WARN and increment that generation's metric exactly once, without changing generation progress.

`historical-0026-omission` changes only `initializePendingMembership`'s seed SELECT, which
then skips every record linked to a cancelled request, and must fail `history/migration_0026`.
Run a control with its own retained `bin/driver`, `MEMBERSHIP_LABEL` and `MEMBERSHIP_INPUTS`,
and a fresh capture directory, using the same named test.
Its nonzero native test exit is not sufficient evidence.
Only the terminal summary's `control=CAUGHT`, with exactly the declared failed assertion
and no missing or unrelated failure, catches it.

The unready-page rows verify that an explicit pending read before readiness is refused
`503 PENDING_GENERATION_NOT_READY` with `Retry-After` and no `pending` or `next_after` member,
and writes the generation-labelled warning and metric.
Through the wire proxy, the unready-anchor row observes one guarded selector returning no candidate
ID, no loading query and no legacy complete query.
It also explains that exact selector with its three captured bindings, including the generation,
on the unready database and requires zero executed active-entry scans.
Activated page comparisons check explicit `limit=100` HTTP pages against authoritative SQL order,
the in-process `Machine.PendingForApprover` complete reader on the same scenario database,
exact per-page contents and decoded cursor boundaries for all four nonempty filters.

For the fast local privilege and evidence-verdict checks and driver smoke, on a disposable PostgreSQL server:

```sh
BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  go test -tags=hotreadsprocess -vet=off ./cmd/cipherd \
  -run '^TestMembership(ActiveCorruptionControls|PriorReadyDoesNotActivateIncomplete|DerivedStorageEvidence|ChurnCompletionIgnoresAsynchronousStatistics|WriterLatencyPreservesContextualJudgment|AnchorRightsExact|ActiveDeleteRightsRollback|DriverSmoke|PSQLNativeSQLState|ObserverJudgesTheActualRunner|ObserverLabelsTransactions|ReadbackPreservesReadyOnActiveMaintenanceFailure|HistoryRequiresTheOmissionCause|HistoryRejectsIncompleteReports|HistoryNullablePredicatesRemainAssertions|HistoryNullableIdentitiesRemainAssertions|FreshBootTraceJudgment|FreshBootRequiresItsCause|FreshBootWitnessReadsServingPrefix|LegacyUpgradeRequiresNativeCause|ScaleFiniteResumption|CommandDeadlineAttribution)$' -count=1 -timeout=60s -v
```

These local tests start no brokers and load no historical corpus.
`TestMembershipActiveCorruptionControls` runs the three corruption/refusal/repair sequences through the same SQL helper as M4, using the real `store.MigrateAll` runner without building another broker.
`TestMembershipPriorReadyDoesNotActivateIncomplete` reads the same signed population through `requests.Machine.PendingPageForApprover` with generation 1 ready, generation 2 incomplete and its active population missing.
It requires the typed `PendingGenerationNotReady` error for the build generation, no rows and an empty continuation rather than a partial page or a complete legacy answer.
It also requires exactly one generation-2 refusal WARN among any other log records and that generation's complete unready counter sample of 1.
`TestMembershipDerivedStorageEvidence` checks the three physical relation readings on a small migrated database with four anchors, two active entries and two generations, each count read under its relation's name.
It also checks the churn snapshot's named exact counts for anchors and active entries.
`TestMembershipChurnCompletionIgnoresAsynchronousStatistics` drives the online-writer churn completion predicate: lagging or early-published tuple counters cannot fail exact committed transitions, while a missing transition, an incomplete pair, a failed or missing relation reading or an impossible anchor or active count fails it.
`TestMembershipWriterLatencyPreservesContextualJudgment` exercises the driver's latency-row judgment and terminal summaries.
An unselected contextual latency or migrate failure, or an original query error, must keep the control `UNKNOWN`/`UNJUDGED`.
Selected one-times and tenfold rows must also require the image and churn facts and successful observations.
`TestMembershipDriverSmoke` uses 209 source rows and checks TCP role identity,
SQLSTATE `42501` with source rollback after revoking anchor UPDATE, the event-id
sequence control, every unique mutation anchor, missing/extra membership rows,
ordering keys, per-page order and cursor corruption.
Its separate index-catalog cases require all six anchor indexes on `pending_memberships`
and all five active indexes on `pending_membership_entries`, valid and ready, with the
creating migrations' canonical `pg_get_indexdef` definitions.
The comparison preserves keys and their order, expressions, INCLUDE columns, predicates,
declared deduplication options and operator classes as PostgreSQL prints them.
Real index replacements test a same-name wrong table in each relation, an anchor predicate,
and active keys, INCLUDE columns, expression, predicate, order, deduplication and a
nondefault operator class.
Each replacement must retain all 11 required names as valid and ready, but fail
`membershipIndexValidity`; restoring the original must pass again.
Each case reads its restore statement from `pg_get_indexdef` before replacing the index,
restores it before returning and registers cleanup for failures.
These cases replace only standalone indexes, keep primary-key constraints and membership
rows unchanged, and run inside the smoke's existing 30-second bound.
In the sequence control, the restricted login inserts three `launcher_credential` records
with no event, then sends the machine terminal event INSERT, unchanged and with no `id`,
once for each record: with the fixture's sequence USAGE, with that USAGE revoked, and with
only USAGE granted back.
Each successful INSERT must commit one new event whose id is above every earlier event id
and at most the sequence's last value, give the anchor a later revision that agrees with a
fresh derivation, and leave `membershipLists` equal.
The derivation decides whether the active entry stays; an undismissed expired machine login keeps one.
The revoked attempt runs only when the effective privilege functions, which count PUBLIC and
inherited grants, show neither USAGE nor UPDATE on the sequence while schema USAGE, the events
INSERT, the source SELECTs and the exact membership inventory are held; otherwise the control
stops as `UNKNOWN`.
That attempt must end with psql exit 3 and `42501`, and the record's source, requests, events,
dismissal, anchor, active entry and current generation row must read as they did before.
The control does not check that the sequence counter is gapless or rolled back.
`TestMembershipAnchorRightsExact` checks the restricted login's exact privileges
and rejects generation-marker UPDATE and PUBLIC function EXECUTE until each is revoked.
`TestMembershipPSQLNativeSQLState` runs that `psql` check as a restricted TCP login and
requires the stopping error's own SQLSTATE: `40001` for a `RAISE` whose message names `42501`,
`42501` for an actual privilege refusal, and no code for an unlisted error or a script with no
error, whatever allowlisted code a message, detail, hint, context, notice or result row holds.
`TestMembershipActiveDeleteRightsRollback` runs the active-DELETE control under both isolation defaults on a small disposable migrated database with one seeded session enrollment, through the same `psql` helper.
Its own reads of the database show that the refused ending left the request pending with an unchanged anchor revision and its active entry, and that the login held its inventoried rights again before the second attempt.
They then show the request denied, the computed anchor kept with a later revision and null intervals, no active entry and equal lists.
These privilege controls do not establish native M4 proof.
`TestMembershipObserverJudgesTheActualRunner` runs `store.MigrateAll` with a size-one pool
on an empty database through the observer.
The size-one row's judgment must accept that run and refuse a second run on the now ready
database, which skips the phase's work.
It shows the observer's classes on the runner's real statements, not native M4 proof.
`TestMembershipObserverLabelsTransactions` sends its own transactions through the observer
to real PostgreSQL, independently of the runner's transaction choices.
It checks bare and explicit `BEGIN` labels, including label clearing after `COMMIT` and `ROLLBACK`.
`TestMembershipHistoryRequiresTheOmissionCause` exercises the history producer's row
judgment and terminal summary for the genuine omission, successful head, ordinary head
assertion failures, missing-anchor SELECTs, wrong causes, unrelated effects and query errors.
`TestMembershipHistoryRejectsIncompleteReports` exercises the same path with every
missing, malformed or duplicate report field, missing reports and protocol errors.
`TestMembershipHistoryNullablePredicatesRemainAssertions` reads true, false, SQL `NULL`,
no-row and failed-query predicates from real PostgreSQL through the history's predicate
helper, then checks the actual head and control row judgments and terminal summaries.
`TestMembershipHistoryNullableIdentitiesRemainAssertions` uses the runner's nullable
identity reader on real PostgreSQL and retains exact version, name, checksum and
applied-checksum comparisons.
It checks matching records, NULL and mismatched identity fields, missing or extra records
and query failures through the historical row judgment and terminal summary.
These deterministic regressions start no broker and need no historical corpus.
`TestMembershipFreshBootTraceJudgment` checks unready call windows on both route paths, interleaved work on other backends, probes, savepoint envelopes, a legacy complete statement and premature loading, and the refusal answer's status, code, `Retry-After` and absent list.
It also checks bounded ready and empty-terminal traces against the cached-refusal shape.
`TestMembershipFreshBootRequiresItsCause` checks the new control rows, exact causes, unrelated and query failures, an invalid migrate readback beside an intended failure, incomplete runs, surviving controls and component-only summary isolation.
`TestMembershipFreshBootWitnessReadsServingPrefix` reads the real serving prefix from disposable PostgreSQL and rejects an absent marker, installed membership trigger, secondary index and membership rows.
`TestMembershipLegacyUpgradeRequiresNativeCause` checks the separate active-maintenance causes and rejects unrelated source errors, partial rollback, wrong actors, missing rights and malformed native reports.
`TestMembershipScaleFiniteResumption` drives the actual two-invocation decision and final judgment with parsed product reports, committed progress and failed second attempts.
`TestMembershipCommandDeadlineAttribution` uses virtual time to spend startup overhead, attribute timer firing and failed SIGTERM, and stop a completed invocation's timer without signaling later work.
These focused regressions are not native fresh-boot or whole-M4 proof.


`MEMBERSHIP_DEPLOYMENT_INPUT` names private captured deployment-contract inputs, including
the actual declaration/readback paths, merged source commit, producer-validator command,
`activeDeadlineSeconds`, command timeout, await margin and serving startup-probe bound.
No synthetic declaration is evidence of the actual deployed contract.
Without the actual merged declaration and readback, the head result remains `UNKNOWN`;
neither compilation nor an ordinary initialization run establishes the final process proof.
The deployment producer's actual typed export and validator remain the authority for
Job failure and successful-migrate-before-serving ordering.

`envoy-broker profiles check <file> [--against <old file>] [--secrets-json <file>] [--private-upstream '<host>=<url> ...' [--cluster-ranges <CIDR prefixes>]]`
reads a profiles file with the broker's own code and exits 1, naming the kind or the profile and
the field, or the parse position, when the broker would not serve that file: its parser holds the
results profile `DISPATCH_RESULTS_TOKEN` to a name and a proxy block of kind `dpop`, and the
start's check of every `dpop` block holds each to one exact host, an allow list and the
`Authorization` header alone.
In a file that declares a kind, a `proxy` block of any kind but `dpop` is refused, naming `kinds`,
which replaced it. A file that declares no kind is read as the broker before the kinds read it,
until every deployment's file declares kinds: each block of no kind, `aws` or `azure` serves its
profile's name behind the block's hosts, headers and `allow`, under a kind of its own that no
`proxy` tag names, and a block's `judge` or `guidance` is refused, naming the source's tag that
holds it now. The results profile `DISPATCH_RESULTS_TOKEN` is outside that older reading: its
block is held to kind `dpop` in every file, since the broker mints and holds that credential and
releases it to nobody.
`--private-upstream` takes the value `BROKER_PROXY_PRIVATE_UPSTREAM` gives the broker, and holds
each destination's address to the start's rule: an address no broker takes as a destination
(loopback, link-local, a metadata server, an IPv6 form that carries an IPv4 address and the rest of
`netaddr.DestinationNever`) and `localhost` exit 2, as a value the setting does not take.
`--cluster-ranges` takes the value `BROKER_AIRLOCK_CLUSTER_RANGES` gives the broker and makes that
rule the start's whole one, so an address outside the private ranges and outside every range given
exits 2 and one inside a range given passes; without it such an address, which only a broker's
`BROKER_AIRLOCK_CLUSTER_RANGES` admit, prints one line saying it was not judged against the
cluster ranges.
On a file it would serve it prints every field of each kind and each profile the file adds and
removes against the file `--against` names, and each field one both files hold changes: a kind's
hosts, headers, variables, ways, `allow` rows, `placeholder_prefix` and `max_grant`; a profile's
source, tier, requesters and `maxGrant`, the kind its `proxy` key names as a string, its own `allow`
rows, its GitHub accounts, repositories, permissions, value and operations selector, its Google scopes, and a `dpop`
block's hosts, headers, `allow` and `kind`.
`github.operations` accepts only `webhook-deliveries`, only with `github.value: app` on a `github-app` source.
It replaces default `GET`/`HEAD` under `/app` with only the exact delivery list and bodyless redelivery pair.
The list accepts only `per_page`, `cursor` and `status` query keys.
The redelivery POST accepts only an ASCII decimal id, with no query or body.
An omitted or empty selector preserves the default scope.
The report names selector changes under `--against`, and the profile fingerprint binds approvals and grants to that selection.
It prints each namespace of the file's `namespaces` list that the file adds or removes, one line
each (`namespace "<name>": added` or `removed`), after the kinds and the profiles; and a file that
declares namespaces gets, after the line that says it is valid, one line naming them all on every
run, `profiles check: <file> declares the namespaces <a>, <b>`, whether or not they changed.
A namespace the file declares is the deployment's own, whose secrets keep any owner; every other
namespace is a person's, the local part of the owner's email.
Who decides a request is no field of the file: it is the source key's `judge` and `guidance` tags;
an old file's proxy block may still set `judge` and guidance, which `--against` reads and drops.
So a pull request changing the deployment's `profiles.json` leaves a reviewer only the question of
whether each of those is right.
It also refuses each fault for which the policy load would refuse a name behind the proxy, with
the load's own rules and in its words, one line each, `profile "<name>": <reason>: <detail>` or
`secret "<name>": <reason>: <detail>`: a `proxy` string that names another kind than its source's
`proxy` tag, a source only the proxy scopes or an `allow` behind no kind, a way or a `max-grant`
the kind does not take, a `github` or `google` block behind a kind whose ways hold no `mint`, a
`github` block on a source that serves no GitHub token, a `google` block on a source that is no
`google-service-account`, a `github` block of `value: app` behind no kind (these three need the
source's type, which `--secrets-json` gives), an `allow` whose source lacks `proxy-narrowed=true`,
a row on a host the kind does not bind, rows outside the kind's `allow`, a tag naming no kind, the
narrowed rule
(`Profiles.NarrowedFaults`) for a secret tagged `proxy-narrowed=true`, and a profile whose source
the load does not serve: refused, absent, or another profile, which is never a source. With
`--secrets-json` it holds the name, namespace and word rules of the load the same way, in its
words: a secret in another person's namespace (`namespace-owner-mismatch`), a secret of no
person's in a namespace the file does not declare (`namespace-undeclared`), a secret named as an
access word (`name-is-access-word`), a dotted secret whose first label is not the kind its `proxy`
tag names (`name-kind-mismatch`), and a profile in a namespace its source's owner does not hold.
For that profile it reports no fault of its blocks or its proxy, since the load reaches none; a
profile the narrowed rule refuses too is reported with the narrowed rule's fault first and the
namespace fault after it, where the load names the narrowed rule alone.
It reads a secret's owner from its `owner` tag, reads an owner that is neither a person, `shared`
nor a group as a service, which it cannot list, and takes no namespace rule for a secret with no
`owner` tag; so a change that removes a namespace, while a secret of a non-person owner still
stands in it, exits 1 with `--against` and names that secret. It reads the
store's tags and not its values, so a source the load refuses for its value, or one still waiting
for its value, reads as a served one. A profile's kind is its own `proxy` string, or else its
source's `proxy` tag, which is in the secret store, not the file: `--secrets-json` reads the tags
from the output of
`gcloud secrets list --filter='name~agent-secrets-' --format='json(name,annotations,expireTime)'`,
and skips a secret that output gives an `expireTime`, which is scheduled for deletion, as the
load's list does. Without `--secrets-json`,
a profile with a `proxy` string is held to all the file decides of it, and each profile with none,
in a file that declares a kind, gets an `UNKNOWN` line naming it; a run that refuses nothing then
exits 3 after the whole report, so a caller that cannot read the store can accept 3 and still fail
on 1.
With `--against`, it lists under `widens` each row of a name's `allow` under the file that its
`allow` under the old file does not cover, for each name behind the proxy under both files (its
profile's own `allow`, else its kind's, else its proxy block's; a missing `allow` allows every
method and path), and each host the change adds to a name. A widening exits 0: the reviewer reads
it, and a gate that must see none reads the list. A name whose `allow` or hosts only the tags give
is listed as not compared. Without `--secrets-json`, a stored secret behind a kind by its own
`proxy` tag cannot be named, so each kind both files declare is compared on its own instead
(`widens kind "<kind>": <row>`, `hosts kind "<kind>": <host> added`). Each of these makes a run
without `--secrets-json` exit 3.
With `--secrets-json`, it lists each secret's `proxy` and `proxy-narrowed` tags, then each name
behind the proxy under the old file and how the file serves it, and exits 1 when a name leaves the
proxy. The old file may be in either form, kinds or the proxy blocks they replaced.
A profile whose proxy block is of kind `dpop`, a capability the broker mints and holds, is held to
the boot's rules for it: one exact host, a non-empty `allow` list none of whose entries is every path
(`""` or `/`), the `Authorization` header alone, and no kind that binds that host.
Its host must also be one private destination's, which only the broker's own
`BROKER_PROXY_PRIVATE_UPSTREAM` names: `--private-upstream '<host>=<url> ...'` checks that too, and
without the flag each such profile gets one line saying its tie to the destination was not checked.
`profiles check` reads no configuration, opens no database and binds nothing.
The removed `envoy-broker airlock-check` exits 2 naming `profiles check`.

For a local stack (Postgres in Docker, or one you run named by `DEV_BROKER_POSTGRES_URL`, the
memory store over a file the script writes, and the clients), run
`packages/envoy/scripts/dev-broker.sh`.

## Google groups

A secret's `owner` tag, and any entry of its `requesters` tag, may name a Google group as `group:`
and the group's lowercase email (`group:approvers@example.com`); an entry that starts `group:` and
holds no lowercase email is refused, as a malformed owner or requester is. Each member of an owner
group decides the secret's requests on the approval page, which Dispatch's Inbox lists for each
member, who may dismiss one once it expires. A member the group's last good read listed, however
old that read is, lists and revokes the grants the group approved, as the one owner of a person's
secret does. No rule stops a member approving a request their own session made, as a sole owner
may approve their own: a group owner is not a second person. An agent-tier secret a group owns
goes to a member's own sessions at once and waits for a member's approval from any other session.
A group in `requesters` admits its members' sessions. A list, revoke or dismissal that names a
group as its approver, rather than a member, is refused `400 APPROVER_IS_GROUP`.

The broker reads the members of each group a served secret names with the Directory API's
`members.list`, nested members included (`internal/cipher/groups`): a group the five-minute policy
load names that it has not read yet, at once, a group whose first read failed included, and every
group once an hour after that. At start, the pod waits up to 15 seconds for its first reads before
it serves. A reread of one secret names no group to read, so a `retag` that names a new group
admits nobody until the next five-minute load reads it. A read that fails keeps the last good
members. A group whose last good read is more than 2 hours old, or that was never read, admits
nobody: no member decides, no session gets its agent-tier secret at once, and a grant a member
approved, or an automatic grant of a member's session, releases nothing from its next release. A
grant the model judge approved for a group's secret rests on no member, so it keeps releasing, and
the judge keeps deciding new requests for that secret, while the profiles in force give the judge
that secret. A `requesters` entry naming such a group cannot say who is on the list, so a
request it decides is denied `requester-group-unread`, a live grant it decides is paused, not
revoked, and releases again once a read lists the person, and an approval of a pending request
waits rather than being recorded. A member the group's last good read listed may still revoke the
group's grants while it is stale, since a revoke only takes power away. Each read writes one log
line, `group members read`, with
`group`, `members` (how many members the broker holds for the group after the read) and `result`:
`ok` at INFO, or the cause at WARN, with Google's reason where Google gave one, and a failed call
named by its class alone. The Directory and IAM calls follow no redirect.

Policy snapshots publish without a lock shared by full loads and single-name rereads.
An ordered on-demand worker registers full-load group interest after publication; rereads
never register groups.
Startup waits for that registration within the same 15-second first-read budget, and crosses
the catch-up load's effect barrier before binding.
The catch-up barrier stops waiting if shutdown arrives before the bind.
A mint that refuses a stored value publishes the source secret's refusal, then waits for that
publication's ordered audit effects within the release's deadline.
Caller cancellation stops neither the refusal nor its effect wait.
Full loads do not wait for those effects.
A single-name reread waits, holding no lock, for the ordered effects of its own publications or its context to end.
Later publications do not extend that wait.
The reread's state is visible through `Get()` before the wait, and ending the wait keeps its existing answer and queued effects unchanged.
The wait includes earlier queued log writes and group registrations, but no full load's store I/O.

The broker reads the members as a reader account, which `BROKER_DIRECTORY_ACCOUNT` names: a
user-managed Google service account that holds Workspace's Groups Reader role and no other, and on
which the broker's own credential holds `roles/iam.serviceAccountTokenCreator`. The broker mints
that account's access token at IAM's `generateAccessToken` with the one scope
`admin.directory.group.member.readonly`, and sends it to the Directory API alone, which refuses
the pod's own token. Unset, the broker reads no group, each read logs
`result="no directory account"`, and every group admits nobody. The broker refuses to start on an
account that `BROKER_SERVICE_ACCOUNT_SECRETS` binds to a secret, since a grant of that secret
would release the token the group read uses. `BROKER_DIRECTORY_URL` is the Directory API's base
URL, Google's `https://admin.googleapis.com` when unset; a test names its stand-in there. It is an
https URL, or http to a loopback host for a run on one machine, since the reader account's token
goes to it.

A grant a member approved records the group as its approver and the member as the person who
decided it, and it releases only while the group admits that member. When the group does not, the
release is refused, and the broker writes one WARN line, `group approval lapsed`, with `grant`,
`record_id`, `secret`, `decider`, `group`, `reason` (`decider is not a member now`) and `at`
(`values`, `airlock` or `reuse`). Where the group is stale or was never read, that is a lapsed
grant: the session is answered `GRANT_NOT_LIVE`, and no other line is written. Where the group was
read in the last 2 hours and does not list the decider, that is a broken approval chain: the
session is answered `403 GRANT_CHAIN_INVALID`, and the line
`broker: a grant's approval chain does not verify; it releases nothing` is written beside it.

## Anthropic federation grants

An `anthropic-federation` secret gives a session an Anthropic access token for one organization,
which the broker gets by workload identity federation as a Google service account
([Anthropic's reference](https://platform.claude.com/docs/en/manage-claude/wif-reference)). Its
stored value is a JSON object: `organization_id` (a UUID), `federation_rule_id` (`fdrl_…`),
`service_account_id` (`svac_…`), `service_account`, the Google service account the broker mints
as (`<id>@<project>.iam.gserviceaccount.com`), and `workspace_id` (`wrkspc_…`), which the value
holds only where the federation rule is enabled for more than one workspace.
`BROKER_SERVICE_ACCOUNT_SECRETS` binds each such secret to one account, as it binds a
`google-service-account` secret: a secret it binds to no account, or whose `service_account` names
another one, releases nothing, and the broker logs `class=binding`. A release mints a new Google
identity token of the bound account for the audience `https://api.anthropic.com` at IAM's
`generateIdToken`, with the account's email in it, and trades it at
`POST https://api.anthropic.com/v1/oauth/token` (the jwt-bearer grant, with the value's ids, and
`workspace_id` only where the value holds one). It refuses a token that does not start
`sk-ant-oat01-`. Each release reads an identity token for its own exchange, which it sends once and
never again: the identity token may be good for one exchange only, so the next release reads a new
one and asks again. A failed mint is logged `class=refused` when Anthropic refused it (its
`401 authentication_error` when no rule admits the token), `class=stored-value` for a value the
decoder refuses, and `class=upstream` for any other failure. The federation rule's
`token_lifetime_seconds` must be 3600 or less: a grant of the secret lasts an hour at most, so the
broker refuses a token that lives longer, `class=refused`, naming that setting. The minted value
expires at the token's own end, which the airlock's proxy reads to mint again five minutes before
it, as it does for every minted value; the release's `expires_at` is the grant's end. A rule that
sets five minutes or less works, but every proxied call then mints again. The secret is human tier
alone (the broker refuses one at agent tier as `type-human-tier`), and a person approves every
release of it: the model judge decides none, whatever seconds its `judge` tag gives the judge, as
for a secret tagged `admin`. It takes a `max-grant` of an hour or less, names its owner in
`requesters` as a `google-service-account` secret does (one person, or one group, beside
registered services), may carry `admin: true`, and carries no `scopes`.

Behind the airlock, such a secret is served by the `anthropic` kind: its `proxy` tag names the
kind, which binds `api.anthropic.com`, the header `Authorization`, the way `mint`, a `max_grant`
of `1h` and an `allow` of `GET`, `POST` and `DELETE` under `/v1/organizations/`, so its token
reaches Anthropic's Admin API alone and never the token exchange or the Messages API on the same
host. The kind also declares the variable `ANTHROPIC_ADMIN_TOKEN`: each release names it for the
secret, and `agent-secrets` puts the placeholder in `ANTHROPIC_ADMIN_TOKEN` and in the variable
named as the secret. A secret narrowed further
carries `proxy-narrowed=true` and one profile with an `allow` of its own inside the kind's. The
local stack mints at stand-ins:
`BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL` names the origin of the `generateIdToken` it reads the
identity token at, and `BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL` the token exchange; a production
start (one whose `BROKER_SECRETS_STORE` is no development store) refuses either, naming it, as it
refuses every `BROKER_AIRLOCK_TEST_*` setting.

## Test

```sh
cd packages/envoy
go test ./internal/cipher/... ./cmd/cipherd/...
```

Postgres-backed tests skip unless `BROKER_TEST_DATABASE_URL` is set;
`packages/envoy/scripts/dev-postgres.sh` starts a local Postgres for them. `FuzzAirlock` skips
unless `AIRLOCK_MODEL` names a built Lean model (`internal/cipher/proxyrules/airlock_fuzz_test.go`).
The broker's docs (`docs/site/src/content/docs/broker/`: `concepts.md`, `operate.md` and
`guides/`) say how its packages, policy, enrollment and CLI work; `cmd/cipher-refgen` writes their
reference pages from the code's doc comments at the docs build, not in `go test`.

`TestTheBinaryBoundsScalarValidity` extends the real token-revocation fixture with scalar validity:
long-lived session, machine and personless tokens, a stored expiry and a not-held deadline that
bound the duration, explicit zero validity, held people, a passed deadline, and the unchanged
inactive and unavailable answers.
`TestThePreviousReleasedVerifierReadsTheExpandedScalarAnswer` runs a verifier built from an actual
published release against this tree's compiled broker.
It skips unless `BROKER_TEST_RELEASED_CLIENT` names the directory that
`packages/envoy/scripts/build-released-scalar-client.sh` wrote.
`TestThePreviousScalarProducerResponse` captures that release's broker's actual answers for the
strict-reader rollout check and also needs the script's `--with-broker` output.
`packages/envoy/scripts/README.md` gives the build, the narrow test commands, the captures and the
negative control of each check.
Run compilation and compiled-process checks on CI or a build Job, not in a shared issue pod.
These tests prove the broker's answer and the released readers' compatibility.
They prove no reader's admission or cache bound: each reader that enforces `valid_for` holds its own
tests.

Cipher's proxy signs each bound host's leaf with a pod's own intermediate; "The proxy's chain" in
`concepts.md` says which names its constraints bind, and in which clients.
A copied intermediate key can sign, for up to 7 days, a certificate with no DNS alternative name that curl, Python and Node accept for a name outside the allowed ones when its common name is one label, such as `localhost`, or a wildcard over two or more labels, such as `*.evil.example` for `a.evil.example`. They refuse a plain name, such as `evil.example`, and a wildcard over one label, such as `*.example`, so for them the key reaches names of one label, and names of three or more labels through a wildcard, but no name of two labels. Bun accepts any name through the common name when the certificate also has a URI, email or registered-ID alternative name. git on GnuTLS rejects every form. Only the 7-day life limits this.
