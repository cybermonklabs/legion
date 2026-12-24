# v-hold-reader negative controls

Tree: `$M/tree` at `b4c246ab615819600b5c66a0a0b1f39a15b66c95` (`$M/tree-commit`).
Every build and test went through `$M/run-mutant.sh` (from 22:00 under `fair-lock.sh`, the last ones as two batches of one ticket each, `batch.sh 1` and `batch.sh 2`); `run.sh` here only calls it and keeps its whole output in `logs/<name>.log`.
`$DB` below is the env word `BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN` (the isolated test server, never the sessions database).
Each patch is one mutant, a `-p1` diff against the tree commit: `pristine/` holds the commit's copy of each file a patch touches, `work/<patch>/` the mutated copy, and `gen-patches.sh` writes the diff.

## Commands

A command is `$M/run-mutant.sh <patch|-> <module dir> <env> -- <args>`.

| id | module dir | env | args after `--` |
|---|---|---|---|
| API | `packages/envoy` | `$DB` | `./internal/cipher/api -run '^TestHoldReader' -v` |
| NATSHOLD | `packages/envoy` | `$DB` | `./internal/cipher/natshold -run '^(TestHoldSnapshotUsesTheRowsTransactionClock\|TestRowSnapshotAndMoveUseOnePhaseRule\|TestTheHoldRead.*)$' -v` |
| CIPHERD | `packages/envoy` | `$DB` | `./cmd/cipherd -run '^TestTheBrokerStartsWithOnlyAGoogleHoldReader$' -v` |
| CONFIG | `packages/envoy` | none | `./internal/cipher/config -run '^TestHoldReadersUseTheProviderAccountParser$' -v` |
| INTEGRATION | `packages/envoy/infra` | `$DB` | `./census/integration -run '^TestStartConsumesVerifiedHoldHandler$' -exec $M/v-hold-reader/with-cli-binaries.sh -v` |

CIPHERD builds the broker binary with `go build` from the patched tree inside the test (`cmdtest.BuildCommand`, no `ENVOY_TEST_BINARIES` set), so the broker carries the mutant.

INTEGRATION runs the test of `//packages/envoy/infra/census/integration:integration_test` outside Bazel.
That target hands the test two prebuilt `envoy-infra` CLIs (untagged, and built with the `hubruletest` configuration tag) through `ENVOY_TEST_BINARIES` and `TEST_SRCDIR`, and the test refuses to build them itself.
`with-cli-binaries.sh` is the `go test -exec` program: inside the runner's lock it builds both CLIs with `go build` from the tree as patched, points those two variables at them, then runs the test binary with its arguments.
The real handler under test is compiled into the test binary from the patched tree.

## Baselines (unmutated tree)

| command | log | result |
|---|---|---|
| API | `logs/base-api.log` | exit 0; `ok  	github.com/sjawhar/envoy/internal/cipher/api	3.077s`; 6 tests PASS |
| NATSHOLD | `logs/base-natshold.log` | exit 0; `ok  	github.com/sjawhar/envoy/internal/cipher/natshold	1.264s`; 4 tests PASS |
| CIPHERD | `logs/base-cipherd.log` | exit 0; `--- PASS: TestTheBrokerStartsWithOnlyAGoogleHoldReader (74.88s)`, `ok  	github.com/sjawhar/envoy/cmd/cipherd	75.187s` |
| CONFIG | `logs/base-config.log` | exit 0; `ok  	github.com/sjawhar/envoy/internal/cipher/config	0.033s`; all 15 subtests PASS |
| INTEGRATION, first run | `logs/base-integration.log` | exit 1: every case answered `token_mint` (`IAM credential mint was refused with HTTP 401`). The pod sets `NO_PROXY='*'`, so the census CLI sent its IAM call to the real service. Main then changed `censusfixture.Env()` in `$M/tree` to clear `NO_PROXY` and `no_proxy`. This run shows the pod's proxy setting, not the code under test. |
| INTEGRATION, after the fixture fix | `logs/base-integration-2.log` | exit 1, 15 of 16 cases FAIL: `actual  : "{\"code\":\"token_mint\",\"message\":\"minted token has no usable expiry claim\"}"`; only `wrong_token_audience_yields_no_reading` PASSES. A defect at the head, not the pod: see "INTEGRATION fails at the head" below. |

## Mutants

### 01-reader-write.patch: the route answers a reader's write (hold-route)

Change: `PUT /v1/nats-hold` takes the hold-read authentication (`routeHandler{auth: authHoldRead, …}`), and `holdReadCaller` refuses only HEAD in place of every method but GET, so the reader's PUT reaches `moveNATSHold`.
Both edits are needed: `holdReadCaller` alone refuses a reader's non-GET request, and only the GET row uses it.
Command: API with `01-reader-write.patch`; `logs/api-01-reader-write.log`; exit 1. KILLED.

```
=== NAME  TestHoldReaderReadsOnlyAVerifiedSnapshot
    nats_hold_reader_test.go:107: reader PUT /v1/nats-hold = 400 {"error":"bad_request","message":"expected_gen is a gen, at least 0, and signed_at an RFC 3339 time at a whole microsecond"}
        , want 403
--- FAIL: TestHoldReaderReadsOnlyAVerifiedSnapshot (0.88s)
FAIL	github.com/sjawhar/envoy/internal/cipher/api	3.452s
```

### 02-unverified-row.patch: the route answers the reader a row that does not verify (hold-route)

Change: the reader's `signedrecord.Verify` refusal in `readNATSHold` is deleted (with its import).
Command: API with `02-unverified-row.patch`; `logs/api-02-unverified-row.log`; exit 1. KILLED.

```
=== NAME  TestHoldReaderReadsOnlyAVerifiedSnapshot
    nats_hold_reader_test.go:123: unverified reader row = 200 {"gen":1,"phase":"released","hold_id":"","reason":"the test restores the row",…,"sig":"","now":"2026-12-23T21:54:19.159815Z","effective_phase":"released","effective_reason":"","effective_at":"2026-12-23T21:54:16.595717Z"}
        , want 409 bad_signature without row
--- FAIL: TestHoldReaderReadsOnlyAVerifiedSnapshot (3.53s)
FAIL	github.com/sjawhar/envoy/internal/cipher/api	20.395s
```

Also run on INTEGRATION (`logs/integration-02-unverified-row.log`, exit 1), but that baseline fails, so the run is no evidence either way.

### 03-unnamed-caller.patch: the route admits a caller the setting does not name (hold-route)

Change: `holdReadCaller` drops `|| !slices.Contains(hold.Readers, verified.Account)` (with the `slices` import), so any verified Google caller of the API audience reads.
Command: API with `03-unnamed-caller.patch`; `logs/api-03-unnamed-caller.log`; exit 1. KILLED.

```
=== RUN   TestHoldReaderReadsOnlyAVerifiedSnapshot/unlisted_caller
    nats_hold_reader_test.go:85: unlisted caller = 200 {"gen":1,"phase":"released","hold_id":"","reason":"the test restores the row",…}
        , want refusal without row
    --- FAIL: TestHoldReaderReadsOnlyAVerifiedSnapshot/unlisted_caller (0.00s)
FAIL	github.com/sjawhar/envoy/internal/cipher/api	4.051s
```

Also run on INTEGRATION (`logs/integration-03-unnamed-caller.log`, exit 1), but that baseline fails, so the run is no evidence either way.

### 04-reader-records.patch: the route admits the reader on /records (hold-route)

Change: `GET /v1/nats-hold/records` takes the hold-read authentication in place of `operatorAuth`.
The control names /records or /cutover; each half is a mutant of its own, so neither rests on the other.
Command: API with `04-reader-records.patch`; `logs/api-04-reader-records.log`; exit 1. KILLED.

```
=== NAME  TestHoldReaderReadsOnlyAVerifiedSnapshot
    nats_hold_reader_test.go:107: reader GET /v1/nats-hold/records?hold_id=hold-r&kind=done = 200 {"records":[]}
        , want 403
--- FAIL: TestHoldReaderReadsOnlyAVerifiedSnapshot (0.78s)
FAIL	github.com/sjawhar/envoy/internal/cipher/api	3.271s
```

### 05-reader-cutover.patch: the route admits the reader on /cutover (hold-route)

Change: `GET /v1/nats-hold/cutover` takes the hold-read authentication in place of `operatorAuth`.
Command: API with `05-reader-cutover.patch`; `logs/api-05-reader-cutover.log`; exit 1. KILLED.

```
=== NAME  TestHoldReaderReadsOnlyAVerifiedSnapshot
    nats_hold_reader_test.go:107: reader GET /v1/nats-hold/cutover = 200 {"families":[]}
        , want 403
--- FAIL: TestHoldReaderReadsOnlyAVerifiedSnapshot (1.27s)
FAIL	github.com/sjawhar/envoy/internal/cipher/api	4.127s
```

### 06-callout-reads-readers.patch: the auth service reads BROKER_NATS_HOLD_READERS (auth-refusal)

Change: `natscallout.Start` reads `BROKER_NATS_HOLD_READERS` from the environment and admits each entry as a `daemon` service (`config.NATSService{Kind: config.NATSDaemon, Account: <entry>, AllProjects: true}`).
Command: CIPHERD with `06-callout-reads-readers.patch`; `logs/cipherd-06-callout-reads-readers.log`; exit 1. KILLED.

```
    nats_hold_reader_test.go:86: hold reader connected to NATS using audience envoy-nats-google without a NATS service entry
--- FAIL: TestTheBrokerStartsWithOnlyAGoogleHoldReader (13.18s)
FAIL	github.com/sjawhar/envoy/cmd/cipherd	13.327s
```

### 07-reader-not-a-google-caller.patch: the start check counts no reader as a Google caller (reader-start)

Change: `config.Load` no longer adds each `BROKER_NATS_HOLD_READERS` entry's kind to the callers the shared identity check counts.
Command: CIPHERD with `07-reader-not-a-google-caller.patch`; `logs/cipherd-07-reader-not-a-google-caller.log`; exit 1. KILLED.

```
    main_test.go:999: the broker exited without ever logging "broker listening":
        {"time":"2026-12-23T23:15:51.60570271Z","severity":"ERROR","message":"broker: fatal","error":"BROKER_GOOGLE_OIDC_AUDIENCE needs a Google caller: a google: entry in BROKER_API_ACCOUNTS or BROKER_NATS_HOLD_READERS, a VM service in BROKER_VM_SERVICES or a google: edge-listener entry in BROKER_NATS_SERVICES; with none, no Google identity token for that audience could ever be accepted"}
--- FAIL: TestTheBrokerStartsWithOnlyAGoogleHoldReader (12.53s)
FAIL	github.com/sjawhar/envoy/cmd/cipherd	12.639s
```

Second run, CONFIG with the same patch; `logs/config-07-reader-not-a-google-caller.log`; exit 1:

```
=== RUN   TestHoldReadersUseTheProviderAccountParser/valid_google:example-reader@example-project.iam.gserviceaccount.com
    nats_hold_readers_test.go:19: a reader-only Google caller cannot start: BROKER_GOOGLE_OIDC_AUDIENCE needs a Google caller: a google: entry in BROKER_API_ACCOUNTS or BROKER_NATS_HOLD_READERS, a VM service in BROKER_VM_SERVICES or a google: edge-listener entry in BROKER_NATS_SERVICES; with none, no Google identity token for that audience could ever be accepted
    --- FAIL: TestHoldReadersUseTheProviderAccountParser/valid_google:example-reader@example-project.iam.gserviceaccount.com (0.00s)
    --- FAIL: TestHoldReadersUseTheProviderAccountParser/valid__google:example-reader@example-project.iam.gserviceaccount.com_,_google:second-reader@example-project.iam.gserviceaccount.com_ (0.00s)
FAIL	github.com/sjawhar/envoy/internal/cipher/config	0.034s
```

### 08-clock-apart.patch: now() read in a transaction apart from the row's (transaction)

Change: `RowSnapshot` reads `select now()` on the pool, in a transaction of its own before the row's, and answers that as `Now` (and hands it to the evaluator).
Command: API with `08-clock-apart.patch`; `logs/api-08-clock-apart.log`; exit 1. KILLED.
The answer's `now` (`22:53:29.98218Z`) precedes the `updated_at` that the row's own transaction shows (`22:53:29.982377Z`; the test's view selects `now()` as `updated_at`):

```
=== RUN   TestHoldReaderKeepsTheSelectedRowsTransactionClock
    nats_hold_reader_clock_test.go:20: route paired selected row with another transaction's clock: {"gen":1,…,"updated_at":"2026-12-23T22:53:29.982377Z",…,"now":"2026-12-23T22:53:29.98218Z","effective_phase":"released","effective_reason":"","effective_at":"2026-12-23T22:53:29.982377Z"}
--- FAIL: TestHoldReaderKeepsTheSelectedRowsTransactionClock (0.34s)
FAIL	github.com/sjawhar/envoy/internal/cipher/api	2.754s
```

Second run, NATSHOLD with the same patch; `logs/natshold-08-clock-apart.log`; exit 1:

```
=== RUN   TestHoldSnapshotUsesTheRowsTransactionClock
    snapshot_test.go:42: snapshot clock 2026-12-23 22:51:52.795813 +0000 UTC differs from the selected row's transaction clock 2026-12-23 22:51:52.796052 +0000 UTC
--- FAIL: TestHoldSnapshotUsesTheRowsTransactionClock (0.18s)
FAIL	github.com/sjawhar/envoy/internal/cipher/natshold	1.315s
```

### 09-snapshot-own-rule.patch: the snapshot read keeps a phase rule of its own (evaluator)

Change: `RowSnapshot` sets `Effective{Phase: row.Phase, At: row.UpdatedAt}` in place of `s.evaluate(row, now)`.
Command: NATSHOLD with `09-snapshot-own-rule.patch`; `logs/natshold-09-snapshot-own-rule.log`; exit 1. KILLED.

```
=== RUN   TestRowSnapshotAndMoveUseOnePhaseRule
    snapshot_test.go:71: fixture snapshot = {Row:0x17afcd459200 Now:2026-12-23 21:15:34.570131 +0000 UTC Effective:{Phase:held Reason: At:2026-12-23 21:15:34.542015 +0000 UTC}}, <nil>, want stored held and effective released
--- FAIL: TestRowSnapshotAndMoveUseOnePhaseRule (0.24s)
FAIL	github.com/sjawhar/envoy/internal/cipher/natshold	1.430s
```

### 10-move-own-rule.patch: Store.Move keeps a phase rule of its own (evaluator)

Change: `Move` sets `effective := Effective{Phase: current.Phase, At: current.UpdatedAt}` in place of `s.evaluate(current, now)` (and drops the then unused `now`).
Command: NATSHOLD with `10-move-own-rule.patch`; `logs/natshold-10-move-own-rule.log`; exit 1. KILLED.

```
=== RUN   TestRowSnapshotAndMoveUseOnePhaseRule
    snapshot_test.go:112: fixture effective released to prepare = {Gen:0 Phase: HoldID: Reason: UpdatedAt:0001-01-01 00:00:00 +0000 UTC UpdatedBy: SignedAt:0001-01-01 00:00:00 +0000 UTC Sig:}, natshold: the hold row may not move to that phase with that hold id: held may not move to "prepare"
--- FAIL: TestRowSnapshotAndMoveUseOnePhaseRule (0.40s)
FAIL	github.com/sjawhar/envoy/internal/cipher/natshold	4.013s
```

### 11-effective-into-phase.patch: the route writes the effective phase into the signed phase field (signed-field)

Change: `readNATSHold` sets `row.Phase = snapshot.Effective.Phase` after the row verifies and passes its floor, before it answers.
Command: NATSHOLD with `11-effective-into-phase.patch`; `logs/natshold-11-effective-into-phase.log`; exit 1. KILLED.
Under the fixture rule (effective released, stored held) the GET answer's signed `phase` reads `released`:

```
=== RUN   TestRowSnapshotAndMoveUseOnePhaseRule
    snapshot_test.go:98: GET changed flat stored fields: {Gen:7 Phase:released HoldID:hold-rule Reason:stored reason UpdatedAt:2026-12-23T22:51:43.837968Z UpdatedBy:stored operator SignedAt:2026-12-23T22:51:43.837968Z Sig:KwPdRmec1x8.…}
--- FAIL: TestRowSnapshotAndMoveUseOnePhaseRule (0.18s)
FAIL	github.com/sjawhar/envoy/internal/cipher/natshold	1.321s
```

### 12-handler-renames-now.patch: one wire field of the handler's answer renamed (integration)

Change: the handler's answer type `holdRead` stops being the shared `natsholdwire.Read` and becomes a struct of its own whose `Now` field is tagged `json:"database_now"`; `natsholdwire`, and with it the census CLI's decoder, keeps `now`.
Command: INTEGRATION with `12-handler-renames-now.patch`; `logs/integration-12-handler-renames-now.log`; exit 1. NOT EVALUATED: the unmutated tree fails the same assertion the same way, so this failure proves nothing.

```
        	Error:      	Not equal:
        	            	expected: "null"
        	            	actual  : "{\"code\":\"token_mint\",\"message\":\"minted token has no usable expiry claim\"}"
    --- PASS: TestStartConsumesVerifiedHoldHandler/wrong_token_audience_yields_no_reading (0.14s)
FAIL	github.com/sjawhar/envoy/infra/census/integration	28.306s
```

### INTEGRATION fails at the head

`TestStartConsumesVerifiedHoldHandler` builds each case's token from `oidctest.Issuer.Claims`, which sets `"aud": []string{audience}` (`internal/oidc/oidctest/issuer.go:753`).
The census CLI reads the minted token's expiry with `idtoken.ParsePayload` (`infra/census/credential.go:159`), whose `Payload.Audience` is a `string` (`google.golang.org/api@v0.312.0/idtoken/validate.go:49`), so an array `aud` fails to decode and the CLI answers `token_mint` / `minted token has no usable expiry claim` before it reads the hold.
The one case that sets `claims["aud"]` to a string (`wrong_token_audience_yields_no_reading`) gets past the mint and passes.
This does not depend on the pod: the same code and module versions run under Bazel. The live workspace's copies of `hold_reader_test.go` and `credential.go` are the same as the tree's (checked with `diff`).
Main fixed it in the code: a Kubernetes TokenRequest token carries a list `aud` too, so `tokenWithExpiry` in `infra/census/credential.go` now decodes only `exp` from the payload, with no `idtoken.ParsePayload`.
Main copied that `credential.go` into `$M/tree`; `batch.sh 3` refuses to run until `cmp` finds the tree's copy equal to the workspace's, and it ran (one fair-lock ticket).
The test is unchanged.
`//packages/envoy/infra/census/integration:integration_test` runs this test in CI.

### INTEGRATION after the credential fix (batch 3)

Baseline: INTEGRATION with `-`; `logs/base-integration-3.log`; exit 0; all 16 cases PASS.

```
--- PASS: TestStartConsumesVerifiedHoldHandler (3.72s)
    --- PASS: TestStartConsumesVerifiedHoldHandler/released_row_yields_the_observed_reading (0.61s)
PASS
ok  	github.com/sjawhar/envoy/infra/census/integration	34.747s
run-mutant: patch=- status=0
```

Mutant 12 on that tree: INTEGRATION with `12-handler-renames-now.patch`; `logs/integration-12-handler-renames-now-3.log`; exit 1. KILLED.
The census CLI, which decodes with the shared `natsholdwire` and so still expects `now`, refuses the real handler's answer and gives no reading:

```
=== RUN   TestStartConsumesVerifiedHoldHandler/released_row_yields_the_observed_reading
    hold_reader_test.go:213:
        	Error:      	Not equal:
        	            	expected: "null"
        	            	actual  : "{\"code\":\"hold_unreadable\",\"message\":\"broker hold answer omits required fields\"}"
        	Messages:   	consumer refused real handler response: {…,"reading":null,"reason":{"code":"hold_unreadable","message":"broker hold answer omits required fields"}}
    --- FAIL: TestStartConsumesVerifiedHoldHandler/released_row_yields_the_observed_reading (0.37s)
FAIL	github.com/sjawhar/envoy/infra/census/integration	39.647s
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-hold-reader/12-handler-renames-now.patch status=1
```

Eight other cases fail as well: every case that expects a reason past the hold read (`hold_recent_release`, `server_build`) reads `hold_unreadable` (hold_reader_test.go:220), and the cases that check the wire's keys find `database_now` where `now` belongs (hold_reader_test.go:262, called at :230).
The no-row, refused-reader and bad-signature cases still pass, because they never reach the renamed field.

## Summary

12 mutants made: 12 KILLED, 0 SURVIVED, 0 not runnable here. Mutant 12 is killed on the tree with Main's `credential.go` fix; on the tree before that fix it could not be judged (above). This check needs no pulumi, helm or docker.

| control | patch | result | assertion that failed |
|---|---|---|---|
| route answers a reader's write | 01 | KILLED | `TestHoldReaderReadsOnlyAVerifiedSnapshot` nats_hold_reader_test.go:107 |
| route answers a row that does not verify | 02 | KILLED | `TestHoldReaderReadsOnlyAVerifiedSnapshot` nats_hold_reader_test.go:123 |
| route admits a caller the setting does not name | 03 | KILLED | `TestHoldReaderReadsOnlyAVerifiedSnapshot/unlisted_caller` nats_hold_reader_test.go:85 |
| route admits the reader on /records | 04 | KILLED | `TestHoldReaderReadsOnlyAVerifiedSnapshot` nats_hold_reader_test.go:107 |
| route admits the reader on /cutover | 05 | KILLED | `TestHoldReaderReadsOnlyAVerifiedSnapshot` nats_hold_reader_test.go:107 |
| auth service reads BROKER_NATS_HOLD_READERS | 06 | KILLED | `TestTheBrokerStartsWithOnlyAGoogleHoldReader` cmd/cipherd/nats_hold_reader_test.go:86 |
| start check counts no reader as a Google caller | 07 | KILLED | `TestTheBrokerStartsWithOnlyAGoogleHoldReader` (broker exits, main_test.go:999); also config nats_hold_readers_test.go:19 |
| now() in a transaction apart from the row's | 08 | KILLED | `TestHoldReaderKeepsTheSelectedRowsTransactionClock` nats_hold_reader_clock_test.go:20; also natshold snapshot_test.go:42 |
| snapshot read keeps its own phase rule | 09 | KILLED | `TestRowSnapshotAndMoveUseOnePhaseRule` snapshot_test.go:71 |
| Store.Move keeps its own phase rule | 10 | KILLED | `TestRowSnapshotAndMoveUseOnePhaseRule` snapshot_test.go:112 |
| route writes effective phase into signed phase | 11 | KILLED | `TestRowSnapshotAndMoveUseOnePhaseRule` snapshot_test.go:98 |
| handler-only wire field rename | 12 | KILLED (after the credential fix) | `TestStartConsumesVerifiedHoldHandler/released_row_yields_the_observed_reading` hold_reader_test.go:213: reason `hold_unreadable` "broker hold answer omits required fields", want null |
