# v-census-start-a: negative controls for Claim, ConfigMap and Hold row

Snapshot: `$M/tree` at commit `b4c246ab615819600b5c66a0a0b1f39a15b66c95` (`$M/tree-commit`), `M=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants`.

Every run used this one command, with no environment words (no census test opens a database):

```
$M/run-mutant.sh <patch|-> packages/envoy/infra -- ./census -run '^TestStart'
```

`batch.sh` ran the runs in two batches, each batch under one fair-lock ticket (`$M/fair-lock.sh $M/v-census-start-a/batch.sh <name>...`, and each run through `FAIR_LOCK_HELD=1 $M/run-mutant.sh`).
`logs/<name>.log` holds the whole output of each run.
`logs/status.txt` holds each run's exit status and duration.

`-run '^TestStart'` selects every test that drives `start`: TestStartClaimsOneJobAndDeletesOnlyItsUID, TestStartRejectsEveryUnsafeWindow, TestStartJudgesEveryDeclaredServerAndGatedPod, TestStartHoldClaimPreservesSameHoldAndScheduledHistory, TestStartUIDConflictNeverForceDeletesReplacement, TestStartSimultaneousClaimsLeaveOneJob, TestStartReportsEndedOwnJob, TestStartReplacementUIDIsNeitherReadNorDeleted, TestStartDetectsHoldSetAndClearAtTheSameStep, TestStartUsesDatabaseClockForEveryEffectiveRelease and TestStartMeasuresGuardThroughJobEndedBeforeLogRead.
The whole package does not pass on this snapshot, so it is not the command.
`logs/00-baseline-all-census-tests.log` is the run with `-run '^Test'`.
It fails only in TestCensusLogPreservesAuthorizedIdentityAndRejectsPartialEvidence, at `reading_test.go:51` (`open testdata/legacy-capture.log: no such file or directory`).
That file is missing because `.gitignore:47:*.log` ignores it, so the commit does not hold it.
I reported this to Main, who renamed the file in the live workspace.
`logs/01-one-run-start-while-active-all-census-tests.log` is an earlier run of mutant 01 with `-run '^Test'`; it fails on the same assertion as the run below.

Not runnable here: none.
Every test these controls name is a fixture test in `./census`; none needs pulumi, helm or docker.

## Baseline

```
$ $M/run-mutant.sh - packages/envoy/infra -- ./census -run '^TestStart'
ok  	github.com/sjawhar/envoy/infra/census	3.047s
run-mutant: patch=- status=0
```

## Summary

26 mutants: 24 killed, 2 survived, 0 not runnable here.

| Patch | Control | Result | Failing assertion |
|---|---|---|---|
| 01 | one-run: start the Job while a census run is active | killed | `start_test.go:207` active_job_reaches_overall_bound, Jobs 900 not zero |
| 02 | one-run: claim by creation time in place of the fixed-name create | killed (see notes) | `claim_test.go:152` TestStartSimultaneousClaimsLeaveOneJob, create refused |
| 03 | scheduled-run: create and then not list | **survived** | none |
| 04 | fresh-read: take the ended nats-census-read as the reading | killed | `claim_test.go:157` TestStartSimultaneousClaimsLeaveOneJob, Jobs 1 not 2; abandoned_* at `start_test.go:157` |
| 05 | claim: delete by name without the UID precondition | killed | `claim_test.go:88` TestStartUIDConflictNeverForceDeletesReplacement, Preconditions nil |
| 06 | grace: let a waiter delete an ended Job at once | killed | `start_test.go:158` abandoned_*_age_30s, "0s" not >= "1m30s" |
| 07 | dead-owner: count the two minutes from completionTime alone | killed | `start_test.go:157` abandoned_Failed_age_*, Reading nil |
| 08 | hold-wait: let a caller with a hold id wait for another starter's run | killed | `claim_test.go:65` active_foreign, active_unheld, scheduled_foreign: deleted false |
| 09 | bound: let the wait pass at its bound | killed | `start_test.go:207` active_job_reaches_overall_bound, Jobs 1 not zero |
| 10 | pod-uid: find the pod by the Job's name | killed (see notes) | `start_test.go:234` controller_label, owner_reference, both_foreign, old_named_pod |
| 11 | history: let a caller with a hold id delete the CronJob's ended scheduled runs | **survived** | none |
| 12 | layout-hold: ignore hold | killed | `start_test.go:285` foreign_layout_hold_read_1 and _2, Reading not nil |
| 13 | layout-hold: read a refused read of envoy-layout-step as no hold | killed | `start_test.go:253` layout_HTTP_403, Reading not nil |
| 14 | layout-change: check only before the Job | killed | `windows_test.go:28` TestStartDetectsHoldSetAndClearAtTheSameStep, Reading not nil |
| 15 | layout-change: compare hold and step by value alone | killed | `windows_test.go:28` TestStartDetectsHoldSetAndClearAtTheSameStep, Reading not nil |
| 16 | release: ignore releasedAt | killed | `start_test.go:301` layout_release_30s, Reading not nil |
| 17 | writer-hold: read only envoy-layout-step | killed | `start_test.go:398` preparefalse, heldfalse (and 11 more rows), Reading not nil |
| 18 | writer-hold: skip the second row read | killed | `start_test.go:398` generation_released_to_released, Reading not nil |
| 19 | backup: read the backup's Job status in place of the hold row | killed | `start_test.go:398` preparefalse, heldfalse, Reading not nil |
| 20 | clock: judge age by the answer's Date | killed | `windows_test.go:53` bound=false_age=30s, bound=true_age=30s, Reading not nil |
| 21 | clock: by the starter's clock when the answer has no now | killed | `start_test.go:398` missing_now, Reading not nil |
| 22 | hold-read: count every no_row as no hold | killed | `start_test.go:398` no_row_enabled, no_row_legacy, Reading not nil |
| 23 | hold-read: count a no_row without hold_read as no hold | killed | `start_test.go:398` no_row_legacy, Reading not nil |
| 24 | no-row: take every no_row as a failed read | killed | `start_test.go:396` no_row_disabled, Reading nil |
| 25 | bound-release: time the minute from the stored updated_at | killed | `start_test.go:398` bound_30s; `windows_test.go:53` bound=true_age=30s, Reading not nil |
| 26 | bound-release: read only the stored phase | killed | `start_test.go:396` bound_1m10s, Reading nil; `start_test.go:398` bound_30s, hold_active not hold_recent_release |

## Claim

### 01-one-run-start-while-active.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/01-one-run-start-while-active.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/active_job_reaches_overall_bound (3.52s)
    start_test.go:207:
        Error:      	Should be zero, but was 900
--- FAIL: TestStartHoldClaimPreservesSameHoldAndScheduledHistory/active_same_hold (0.03s)
    claim_test.go:55:
        Error:      	Not equal:
                    	expected: string("other-uid")
                    	actual  : types.UID("job-1")
run-mutant: patch=.../01-one-run-start-while-active.patch status=1
```

### 02-one-run-claim-by-creation-time.patch: killed (see notes)

`$M/run-mutant.sh $M/v-census-start-a/02-one-run-claim-by-creation-time.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartSimultaneousClaimsLeaveOneJob (0.02s)
    claim_test.go:152:
        Error:      	Received unexpected error:
                    	cannot atomically create Job/nats-census-read
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/clones_template_and_cleans_owned_UID (0.02s)
    start_test.go:119:
        Error:      	Received unexpected error:
                    	cannot atomically create Job/nats-census-read
run-mutant: patch=.../02-one-run-claim-by-creation-time.patch status=1
```

Every test that creates a Job fails the same way (60 `--- FAIL` lines).
The fixture answers a create 400 unless its name is `nats-census-read` (`censusfixture/fixture.go`, `job.Name != "nats-census-read"`).
So the kill comes from the fixture's refusal of a generated name.
The one-Job assertion (`require.Equal(t, 1, maxActive)`, `claim_test.go:155`) is never reached: the fixture keeps one Job slot and cannot hold two Jobs at once.

### 03-scheduled-run-no-list-after-create.patch: SURVIVED

`$M/run-mutant.sh $M/v-census-start-a/03-scheduled-run-no-list-after-create.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 0

```
ok  	github.com/sjawhar/envoy/infra/census	3.593s
run-mutant: patch=.../03-scheduled-run-no-list-after-create.patch status=0
```

The subtest `after_create_retakes_safety_observations` returns a scheduled run at the second Job list.
With no list after the create there is no second list in that pass, and the starter reads its first claim.
The subtest asserts only `Reading != nil` and `reads >= 2`, and both hold.
Missing assertion: when a scheduled run is active after the create, the starter deletes its own Job by its UID and the reading comes from a second claim.
Proposed test: `proposed-tests/start_test.go.snippet`.
Proof: the test passes on the baseline and fails on this mutant (both runs below).

### 04-fresh-read-ended-job-as-reading.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/04-fresh-read-ended-job-as-reading.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartSimultaneousClaimsLeaveOneJob (0.03s)
    claim_test.go:157:
        Error:      	Not equal:
                    	expected: 2
                    	actual  : 1
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/abandoned_Failed_age_3m0s (0.01s)
    start_test.go:157:
        Error:      	Received unexpected error:
                    	cannot observe the claimed census Job
run-mutant: patch=.../04-fresh-read-ended-job-as-reading.patch status=1
```

At `claim_test.go:157` the second starter read the first starter's ended Job and created none of its own.
The four abandoned_* subtests, `ended_one_off_same_hold` and TestStartUIDConflictNeverForceDeletesReplacement fail at the helper's `require.NoError` (`start_test.go:77`).
Their hook lists the stale Job, but the fixture holds no Job to answer the starter's read of it.

### 05-claim-delete-without-uid.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/05-claim-delete-without-uid.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartUIDConflictNeverForceDeletesReplacement (0.00s)
    claim_test.go:88:
        Error:      	Expected value not to be nil.
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/clones_template_and_cleans_owned_UID (0.02s)
    start_test.go:120:
        Error:      	Expected value not to be nil.
run-mutant: patch=.../05-claim-delete-without-uid.patch status=1
```

`claim_test.go:88` is `require.NotNil(t, options.Preconditions)`.
The fixture answers a delete with no UID precondition 409, so `clones_template_and_cleans_owned_UID` stops at `require.NotNil(t, result.Reading)` (`:120`), before its own `deleted.Preconditions` check (`:129`).
46 `--- FAIL` lines in all.

### 06-grace-delete-at-once.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/06-grace-delete-at-once.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/abandoned_Complete_age_30s (0.02s)
    start_test.go:158:
        Error:      	"0s" is not greater than or equal to "1m30s"
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/abandoned_Failed_age_30s (0.02s)
    start_test.go:158:
        Error:      	"0s" is not greater than or equal to "1m30s"
run-mutant: patch=.../06-grace-delete-at-once.patch status=1
```

### 07-dead-owner-completion-time.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/07-dead-owner-completion-time.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/abandoned_Failed_age_30s (0.37s)
    start_test.go:157:
        Error:      	Expected value not to be nil.
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/abandoned_Failed_age_3m0s (0.46s)
    start_test.go:157:
        Error:      	Expected value not to be nil.
run-mutant: patch=.../07-dead-owner-completion-time.patch status=1
```

The abandoned_Complete_* rows fail on the same line too: the test's Jobs carry no `completionTime`.
The Failed rows hold the dead-owner case, since a failed Job has no `completionTime`.

### 08-hold-wait-foreign-run.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/08-hold-wait-foreign-run.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartHoldClaimPreservesSameHoldAndScheduledHistory/active_foreign (0.35s)
    claim_test.go:65:
        Error:      	Not equal:
                    	expected: true
                    	actual  : false
--- FAIL: TestStartHoldClaimPreservesSameHoldAndScheduledHistory/active_unheld (0.35s)
    claim_test.go:65: (same)
--- FAIL: TestStartHoldClaimPreservesSameHoldAndScheduledHistory/scheduled_foreign (0.34s)
    claim_test.go:65: (same)
run-mutant: patch=.../08-hold-wait-foreign-run.patch status=1
```

### 09-bound-wait-passes.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/09-bound-wait-passes.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/active_job_reaches_overall_bound (0.37s)
    start_test.go:207:
        Error:      	Should be zero, but was 1
--- FAIL: TestStartUIDConflictNeverForceDeletesReplacement (0.70s)
    claim_test.go:99:
        Error:      	Should be zero, but was 1
run-mutant: patch=.../09-bound-wait-passes.patch status=1
```

### 10-pod-uid-by-job-name.patch: killed (see notes)

`$M/run-mutant.sh $M/v-census-start-a/10-pod-uid-by-job-name.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/old_named_pod (0.01s)
    start_test.go:234:
        Error:      	Received unexpected error:
                    	cannot read the claimed census pod log
(controller_label, owner_reference and both_foreign fail with the same lines)
run-mutant: patch=.../10-pod-uid-by-job-name.patch status=1
```

The mutant selects the hook's pod `nats-census-read-old` and asks for its log.
The fixture has no such log and answers 404, so the run ends at the helper's `require.NoError` (`start_test.go:77`, called from `:234`).
The subtest's own check that no request reads `nats-census-read-old/log` (`:236`) is not reached.

### 11-history-delete-ended-scheduled.patch: SURVIVED

`$M/run-mutant.sh $M/v-census-start-a/11-history-delete-ended-scheduled.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 0

```
ok  	github.com/sjawhar/envoy/infra/census	3.193s
run-mutant: patch=.../11-history-delete-ended-scheduled.patch status=0
```

In the `ended_scheduled` row the hook sets `present = false` at the first list.
It counts a delete only while `present` is true, so the mutant's `DELETE .../jobs/nats-census-123` goes uncounted: the fixture answers it 404 and the starter goes on.
`require.Equal(t, tc.wantDelete, deleted)` (`claim_test.go:65`) still sees false.
Missing assertion: no delete request for the ended scheduled run.
Proposed test: `proposed-tests/claim_test.go.snippet`.
Proof: the test passes on the baseline and fails on this mutant (both runs below).

## ConfigMap

### 12-layout-hold-ignore-hold.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/12-layout-hold-ignore-hold.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/foreign_layout_hold_read_1 (0.02s)
    start_test.go:285:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", FinishedAt:"2026-12-23T12:00:00Z", GuardLookbackNanos:"0", Servers:[]census.Serv[…]
--- FAIL: TestStartRejectsEveryUnsafeWindow/foreign_layout_hold_read_2 (0.02s)
    start_test.go:285: (same)
run-mutant: patch=.../12-layout-hold-ignore-hold.patch status=1
```

### 13-layout-hold-refused-read-no-hold.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/13-layout-hold-refused-read-no-hold.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/layout_HTTP_403 (0.01s)
    start_test.go:253:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
run-mutant: patch=.../13-layout-hold-refused-read-no-hold.patch status=1
```

The mutant is in `layoutstep.Observe`: a forbidden read becomes an existing observation with no hold.
It must carry a resourceVersion (`"forbidden"`).
Without one, `observeSafety`'s separate empty-resourceVersion guard refuses it with the same code, `layout_unreadable`, and the mutant would change nothing the census returns.

### 14-layout-change-check-before-only.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/14-layout-change-check-before-only.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartDetectsHoldSetAndClearAtTheSameStep (0.02s)
    windows_test.go:28:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
--- FAIL: TestStartRejectsEveryUnsafeWindow/foreign_layout_hold_read_2 (0.02s)
    start_test.go:285:
        Error:      	Expected nil, but got: &census.Reading{[…]
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/before_create_retakes_safety_observations (0.02s)
    start_test.go:192:
        Error:      	"1" is not greater than or equal to "2"
run-mutant: patch=.../14-layout-change-check-before-only.patch status=1
```

The before and after reads share `observeSafety`, so the mutant gives it the before observation for the after call and skips the ConfigMap read there.

### 15-layout-change-compare-by-value.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/15-layout-change-compare-by-value.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartDetectsHoldSetAndClearAtTheSameStep (0.02s)
    windows_test.go:28:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
run-mutant: patch=.../15-layout-change-compare-by-value.patch status=1
```

### 16-release-ignore-releasedat.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/16-release-ignore-releasedat.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/layout_release_30s (0.02s)
    start_test.go:301:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
run-mutant: patch=.../16-release-ignore-releasedat.patch status=1
```

## Hold row

### 17-writer-hold-layout-only.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/17-writer-hold-layout-only.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/preparefalse (0.01s)
    start_test.go:398:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
--- FAIL: TestStartRejectsEveryUnsafeWindow/heldfalse (0.01s)
    start_test.go:398: (same)
run-mutant: patch=.../17-writer-hold-layout-only.patch status=1
```

Also failing on `start_test.go:398`: recent_released, generation_released_to_released, route_refused, route_failed, no_row_enabled, no_row_legacy, bound_30s, missing_now, future_updated, invalid_effective and missing_signed_field; and `windows_test.go:53` bound=false_age=30s and bound=true_age=30s.

### 18-writer-hold-skip-second-row-read.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/18-writer-hold-skip-second-row-read.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/generation_released_to_released (0.02s)
    start_test.go:398:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
run-mutant: patch=.../18-writer-hold-skip-second-row-read.patch status=1
```

As in 14, the mutant passes the before observation into the shared `observeSafety` for the after call, which then reads no hold row.

### 19-backup-job-status.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/19-backup-job-status.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/preparefalse (0.02s)
    start_test.go:398:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
--- FAIL: TestStartRejectsEveryUnsafeWindow/heldfalse (0.02s)
    start_test.go:398: (same)
run-mutant: patch=.../19-backup-job-status.patch status=1
```

The mutant reads Job `<hold_id>` in the hub namespace when the row shows another caller's hold, and takes a Job that is not found or has ended as no hold.
The fixture has no backup Job and answers 404.

### 20-clock-answer-date.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/20-clock-answer-date.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartUsesDatabaseClockForEveryEffectiveRelease/bound=false_age=30s (0.02s)
    windows_test.go:53:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
--- FAIL: TestStartUsesDatabaseClockForEveryEffectiveRelease/bound=true_age=30s (0.02s)
    windows_test.go:53: (same)
--- FAIL: TestStartRejectsEveryUnsafeWindow/recent_released (0.02s)
    start_test.go:398: (same)
--- FAIL: TestStartRejectsEveryUnsafeWindow/bound_30s (0.02s)
    start_test.go:398: (same)
run-mutant: patch=.../20-clock-answer-date.patch status=1
```

### 21-clock-starter-clock-without-now.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/21-clock-starter-clock-without-now.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/missing_now (0.02s)
    start_test.go:398:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
run-mutant: patch=.../21-clock-starter-clock-without-now.patch status=1
```

The mutant also stops requiring the `now` field.
Without that, the required-field check refuses the answer before the clock is read, and the mutant would change nothing the census returns.

### 22-hold-read-every-no-row.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/22-hold-read-every-no-row.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/no_row_enabled (0.02s)
    start_test.go:398:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
--- FAIL: TestStartRejectsEveryUnsafeWindow/no_row_legacy (0.02s)
    start_test.go:398: (same)
run-mutant: patch=.../22-hold-read-every-no-row.patch status=1
```

### 23-hold-read-no-row-without-hold-read.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/23-hold-read-no-row-without-hold-read.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/no_row_legacy (0.01s)
    start_test.go:398:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
run-mutant: patch=.../23-hold-read-no-row-without-hold-read.patch status=1
```

The mutant also stops requiring `hold_read` in the strict decode.
Without that, the decode refuses the answer first, and the mutant would change nothing the census returns.

### 24-no-row-failed-read.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/24-no-row-failed-read.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/no_row_disabled (0.04s)
    start_test.go:396:
        Error:      	Expected value not to be nil.
run-mutant: patch=.../24-no-row-failed-read.patch status=1
```

### 25-bound-release-updated-at.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/25-bound-release-updated-at.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/bound_30s (0.02s)
    start_test.go:398:
        Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", […]
--- FAIL: TestStartUsesDatabaseClockForEveryEffectiveRelease/bound=true_age=30s (0.02s)
    windows_test.go:53: (same)
run-mutant: patch=.../25-bound-release-updated-at.patch status=1
```

### 26-bound-release-stored-phase.patch: killed

`$M/run-mutant.sh $M/v-census-start-a/26-bound-release-stored-phase.patch packages/envoy/infra -- ./census -run '^TestStart'`: exit 1

```
--- FAIL: TestStartRejectsEveryUnsafeWindow/bound_1m10s (0.04s)
    start_test.go:396:
        Error:      	Expected value not to be nil.
--- FAIL: TestStartRejectsEveryUnsafeWindow/bound_30s (0.03s)
    start_test.go:398:
        Error:      	Not equal:
                    	expected: "hold_recent_release"
                    	actual  : "hold_active"
--- FAIL: TestStartUsesDatabaseClockForEveryEffectiveRelease/bound=true_age=1m10s (0.03s)
    windows_test.go:55:
        Error:      	Expected value not to be nil.
run-mutant: patch=.../26-bound-release-stored-phase.patch status=1
```

## Survivors: proposed tests and their proof

Each proof applies the proposed test alone (it must pass), then the proposed test together with the mutant (it must fail), through the same runner command.
The patches are in `proposed-tests/`.

### 03 (scheduled-run): `proposed-tests/start_test.go.snippet`

New subtest of TestStartClaimsOneJobAndDeletesOnlyItsUID: "scheduled run active after create releases the claim and creates again".

```
$ $M/run-mutant.sh $M/v-census-start-a/proposed-tests/t03-test-only.patch packages/envoy/infra -- ./census -run '^TestStart'
ok  	github.com/sjawhar/envoy/infra/census	3.528s
run-mutant: patch=.../proposed-tests/t03-test-only.patch status=0

$ $M/run-mutant.sh $M/v-census-start-a/proposed-tests/t03-test-with-mutant-03.patch packages/envoy/infra -- ./census -run '^TestStart'
--- FAIL: TestStartClaimsOneJobAndDeletesOnlyItsUID/scheduled_run_active_after_create_releases_the_claim_and_creates_again (0.02s)
    start_test.go:215:
        Error:      	Not equal:
                    	expected: []string{"job-1", "job-2"}
                    	actual  : []string{"job-1"}
        Messages:   	the first claim must be released while the scheduled run is active, and the reading must come from a second claim
run-mutant: patch=.../proposed-tests/t03-test-with-mutant-03.patch status=1
```

### 11 (history): `proposed-tests/claim_test.go.snippet`

One added assertion in each row of TestStartHoldClaimPreservesSameHoldAndScheduledHistory: no row that keeps its Job sends a delete for it.

```
$ $M/run-mutant.sh $M/v-census-start-a/proposed-tests/t11-test-only.patch packages/envoy/infra -- ./census -run '^TestStart'
ok  	github.com/sjawhar/envoy/infra/census	4.296s
run-mutant: patch=.../proposed-tests/t11-test-only.patch status=0

$ $M/run-mutant.sh $M/v-census-start-a/proposed-tests/t11-test-with-mutant-11.patch packages/envoy/infra -- ./census -run '^TestStart'
--- FAIL: TestStartHoldClaimPreservesSameHoldAndScheduledHistory/ended_scheduled (0.07s)
    claim_test.go:67:
        Error:      	[]string{"GET /apis/batch/v1/namespaces/census/jobs", "DELETE /apis/batch/v1/namespaces/census/jobs/nats-census-123", […]} should not contain "DELETE /apis/batch/v1/namespaces/census/jobs/nats-census-123"
run-mutant: patch=.../proposed-tests/t11-test-with-mutant-11.patch status=1
```

## Notes

- Killed through a fixture refusal rather than the control's own assertion: 02 (create of a generated name answered 400) and 10 (log of the old pod answered 404).
  Both fail inside the tests the control names, and neither fails on a compile error.
  For 02, no Job-count assertion can see two Jobs while the fixture holds one Job slot.
- 04 also fails abandoned_* through the fixture having no stale Job to read; its direct fresh-read failure is `claim_test.go:157`.
- I did not run the survivors against the CLI tests (`cmd/envoy-infra/census_test.go`) or `census/integration`.
  Neither file names a hold id or a scheduled run (a grep for `scheduled`, `nats-census-<digits>`, `census-hold-id` and `HoldID` finds nothing), and the fixture's Job list holds only its own one Job.
  So neither file can reach the active scheduled run that 03 needs or the hold caller that 11 needs [INFERENCE from the source, not run].
- I ran only `./census`, as the assignment says.
  Mutant 13 changes `layoutstep.Observe`, whose own tests (`./layoutstep`, v-step-read's) I did not run.
- Excerpts cut long `census.Reading` values with `[…]`; the whole lines are in `logs/`.
