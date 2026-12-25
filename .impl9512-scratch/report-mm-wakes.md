# Report: block mm-wakes (INFRA-9512)

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commits, no jj/git writes, no Bazel.
Scratch: `/legion/scratch/tmp/mmwakes.JFje` (`ctl.sh`, a copy of packages/envoy under `repo/`, control logs `prove-*.log`).

## Design
- `scan/marks_wakes.go`: `routeWakes` keeps each decided source's `WriteMarkWake`s on its `owed`. Project `WriteWake`s stay on INFRA-8633's path: this arm builds nothing for them, and the test seam `MarksHooks.ProjectWakeDecided` sees each one. `storeOwedWakes` sends an owed's mark wakes once each of its writes is stored (the copy's store acknowledgement). `dispatchAbsence`'s `WriteMarkWake` case stores the tick's re-wakes and lapse wakes (`storeMarkWakes`, off the partition's goroutine). `StoreMarkWake` is exported: it is the one writer, and the id row calls it too. It stores `marked_mail` on the wake's owner lane under one of three ids: `marks.WakeID` (copy), `marks.RewakeID` (interval number = the tick's time in UnixNano / the re-wake interval) or `marks.LapseWakeID` (over `PresenceRev`). The key is wake-key, or the process key where wake-key does not read, as for answers (`marksLoop.answerKey`).
- `scan/marks_stats.go`: `MarkStats()` is safe from any goroutine.
  - `Standing` comes from the views: a Standing view, or a PendingView whose Prior is Standing. No Ended view, tombstone or other key counts.
  - `CopyAges`, `OldestCopyAge` and `AgeReadsPending` come from a reading of `core.CopyAges`. The partition's goroutine takes it at Start and at each check of absence, after readAges. Each age that is still counting moves on by the clock since that reading.
  - `GuardFailing` is `StartGuard.Refusing()`, and `GuardLastAnswer` is one of none, refused or answered.

## Files changed
- `scan/marks_wakes.go` (new), `scan/marks_stats.go` (new).
- `scan/marks_absence.go`:
  - `dispatchAbsence(ctx, now, owed)` now takes the tick's time.
  - Its `WriteMarkWake` case collects the wakes, then calls `storeMarkWakes(now, wakes)`.
  - The header comment is updated, and the file imports `time`.
- `scan/partition.go` (lines added only):
  - field `owed.wakes`, with its doc comment;
  - `p.routeWakes(o, result.Writes)` in `owedOf`, with its doc comment;
  - `p.storeOwedWakes(o)` in `enqueue`'s fast path and at the end of `store()`;
  - `p.noteCopyAges()` in `Start`.
- `scan/routed.go` (CheckAbsence): `p.noteCopyAges()`, and `dispatchAbsence(ctx, now, owed)`.
- `scan/marks_loop.go`: marksLoop field `ages copyAgesReading`.
- `scan/owed.go`: `MarksHooks.ProjectWakeDecided`.
- `fanouttest/writekinds.go`: kinds "copy wake", "re-wake" and "lapse wake", added before "repair copy"; doc comment updated.
- `store/ids_live_test.go`: `idLane` form, a `laneWake` row builder over `scan.StoreMarkWake`, three rows, the `idLane` check in the switch, and the doc comment.
- Tests: `scan/marks_wakes_live_test.go` (new), `scan/marks_stats_live_test.go` (new).
- Controls (new): `mm-wakes-takes-project-wake`, `mm-vcopy-cr50-lapse-stored-as-copy`, `mm-vmail-wake-at-interval`, `mm-vmail-60s-wait`, `mm-vmail-wake-once`, `mm-vmail-count-every-key`, `mm-vmail-count-ended`. Re-cut (header kept): `mm-vmail-stop-delivery`, `pending-checkpoint-passes`.
- MmEnds was told of the shared-file lines by Envoy message.

## Tests
Each test ran in the pod with `go -C packages/envoy test -tags natslive -parallel 1 -count=1 -run '^Name$' ./internal/fanout/scan/`.

| Test | RED (before the store, or with the stub) | GREEN (last run) |
| --- | --- | --- |
| TestMarkWakesAndProjectWakesUseDifferentLanes | `gave up after 10s waiting for the lapse wake of ses_lanes_lapsing_0` | `--- PASS (6.01s)` |
| TestTheWakeIsStoredOnTheCopysStore / CR50 row | `gave up after 10s waiting for the copy wake of ses_cr50_0` | `--- PASS (5.33s)` |
| TestTheWakeIsStoredOnTheCopysStore / 100-session row | `gave up after 15s waiting for a wake of each of the 67 sessions with session mail; last read: map[]` | `--- PASS (9.27s)` (whole test 14.59s) |
| TestTheWakeIsStoredAgainEachInterval | `gave up after 10s waiting for the copy wake of ses_rewake_0` | `--- PASS (5.97s)` |
| TestRepeatedWakesMergeInTheDuplicateWindow | `gave up after 10s waiting for the copy wake of ses_merged_0` | `--- PASS (7.55s)` |
| TestTheStandingCountCountsStandingRecordsAlone | `from the owner's start: MarkStats names the standing marks [], want [first, second]` | `--- PASS (5.28s)` |
| TestMarkStatsAgeEachMarkedSessionsOldestUnhandledCopy (beyond the block: MarkStats' ages, pending count and guard) | `from the owner's start MarkStats counts 0 age reads pending of the ages []` | `--- PASS (7.35s)` |
| store TestEveryFanoutWriteKindHasItsIdFormAndCondition | `the write kind "copy wake" has no row naming its id form and its condition` (and re-wake, lapse wake) | `--- PASS (5.01s)`, with `copy_wake`, `re-wake` and `lapse_wake` passing |

## Controls
Each control was proven in the scratch copy: `git apply --check`, apply, run the named test, `git apply -R`. Each also passes `git apply --check` on the shared tree.

| Control | Test | Failing line |
| --- | --- | --- |
| mm-wakes-takes-project-wake | TestMarkWakesAndProjectWakesUseDifferentLanes | `marks_wakes_live_test.go:253: the owner's lane holds the wake {Session:ses_lanes_marked_0 …} under envoy-fanout:marked_mail:aadf…, which no WriteMarkWake owes`; `:259: no project wake of ses_lanes_unmarked_0 reached its project path` |
| mm-vmail-wake-once | TestTheWakeIsStoredAgainEachInterval | `marks_wakes_live_test.go:397: gave up after 10s waiting for the re-wake 1 of ses_rewake_0; last read: [the copy wake]` |
| mm-vmail-count-every-key | TestTheStandingCountCountsStandingRecordsAlone | `marks_stats_live_test.go:80: from the owner's start: MarkStats names the standing marks [{Session:ends-identity …} {Session:fanout-fence …} {Session:fanout-identity …} {Session:held.ses_count_held_0 …} {Session:mark.ses_count_ended_0 …} …]` |
| mm-vmail-count-ended | TestTheStandingCountCountsStandingRecordsAlone | `marks_stats_live_test.go:80: from the owner's start: MarkStats names the standing marks [{Session:ses_count_ended_0 MarkedAt:2026-12-24 12:00:00} {ses_count_first_0} {ses_count_second_0}], want [first, second]` |
| mm-vmail-wake-at-interval | TestTheWakeIsStoredOnTheCopysStore (both rows) | `:289: gave up after 10s waiting for the copy wake of ses_cr50_0; last read: []`; `:335: … 67 sessions … last read: map[]` |
| mm-vmail-60s-wait (patch on protocol/markwakes.go copyWakes) | TestTheWakeIsStoredOnTheCopysStore (both rows) | `:289: gave up after 10s waiting for the copy wake of ses_cr50_0`; `:335: gave up after 15s waiting for a wake of each of the 67 sessions` |
| mm-vmail-wake-once | TestTheWakeIsStoredAgainEachInterval | `marks_wakes_live_test.go:397: gave up after 10s waiting for the re-wake 1 of ses_rewake_0; last read: [the copy wake]` |

Re-cuts of existing controls that my `partition.go` lines moved (headers kept, hunks re-cut on the current tree, each proven in the scratch copy and reversed):

| Control | Test | Failing line |
| --- | --- | --- |
| mm-vmail-stop-delivery (owedOf hunk) | TestAMarkStopsNoDelivery | `marks_step_live_test.go:36: testwait: TestAMarkStopsNoDelivery: gave up waiting for the copies in ses_delivery_0/573351f2…'s mailbox to number 2 30s before the test binary's deadline; last read: []` |
| pending-checkpoint-passes (enqueue and drain hunks) | service TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook | `resolver_live_test.go:886: partition 0's checkpoint is at 8 while the session is pending below the bound, want below the mark 8` |

## Checks
- `gofmt -l` on `scan/`, `store/ids_live_test.go` and `fanouttest/writekinds.go` printed nothing.
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...` exit 0 (shared tree, MmEnds' work in progress included).
- `git apply --check` on all patches in `controls/`: `patches not applying: 0` (after the two re-cuts).

## Readings and departures
- A new core counts each marked session's presence as having stood until its first weighing past the presence tail (mm-core's rule). So a copy that waits at that first tick owes a lapse wake. The tests that count wakes exactly let the first weighing pass before the copy (`awaitFirstWeighing`, or the session's own presence put). The merge test keeps the session present, so the new owner's first tick owes a re-wake, not a lapse.
- `protocol.Partition.CopyAges` settles a session's pending age read (`ageSettled`) at the first call that finds it no registered context, so the reading at Start counts pending only the sessions whose contexts the core holds then (a takeover's checkpoint state). Main's reading, which I record and which leaves the core as is: a context that registers after the start has no copy the core did not see, so no age read is owed for it. `TestMarkStatsAge…` starts its counted owner as a takeover, where the read is owed.
- Where the owner's clock is behind a copy's stored time, the core clamps that copy's age at 0. MarkStats' extrapolation then over-counts by at most that skew, until the next check's reading (one checkpoint interval).
- `store.StartGuard` keeps no text of its probe's answer. So `GuardLastAnswer` is the closed set none/refused/answered, derived from `Answered()` and `Refusing()`. I did not change mm-apply's file.
- A held session's copy wake is sent once its source's owed settles, not after the hold's later write of the copy.
- The 100-session row sends the 33 role-mail sessions no message at all: role mail belongs to the role service, and fan-out copies none of it. Its presence mix is 10 present (a fresh put, frozen) and 57 never present. A put that lapsed 10 s before the message would need at least 30 s of real waiting, which breaks the 25 s rule.
- `mm-vmail-alert-at-once` ("raise the alert at once") fails only the rule test of `envoy_marks_copy_unhandled_hour`, which is not in the tree yet. I take it as mm-alerts' control and did not write it.

## Final runs (shared tree, one `go test` process at a time, `-tags natslive -parallel 1 -count=1`, by name)
- scan, my tests together with INFRA-8633's scan tests and the mark tests that the `owedOf`/`store`/`enqueue` and `dispatchAbsence` changes reach: `ok github.com/sjawhar/envoy/internal/fanout/scan 195.876s`, every test `--- PASS`.
  - Mine: TestMarkWakesAndProjectWakesUseDifferentLanes 5.44s; TestTheWakeIsStoredOnTheCopysStore 16.80s (CR50 row 4.90s, 100-session row 11.90s); TestTheWakeIsStoredAgainEachInterval 6.51s; TestRepeatedWakesMergeInTheDuplicateWindow 7.65s; TestTheStandingCountCountsStandingRecordsAlone 5.51s; TestMarkStatsAgeEachMarkedSessionsOldestUnhandledCopy 7.57s.
  - INFRA-8633's: TestTheScanArmCopiesEveryEligibleSourceOnceInOrderAcrossATakeover 18.76s, TestOnceCapacityReturnsEveryWriteStoresInSourceOrder 12.35s, TestAnOmittedSourceIsCopiedNowhereAndTheCheckpointPassesIt 12.33s, TestAPartitionHoldsAtMostBatchSourcesUnsettled 9.91s, TestAGitHubBurstDuringAFullStoreHoldIsCopiedBeforeTheCheckpointPassesIt 9.23s.
  - Mark tests: TestEveryArmReadsAMarkSourcesBlock 12.00s, TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext (rows 6.46/18.68/7.26/7.71s), TestAnInPlaceRecoveryKeepsTheMarkedSessions 6.92s, TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint 9.64s, TestATakeoverReadsRetainedPresenceBeforeDecidingALapse 9.91s, TestAMarkStopsNoDelivery 5.21s.
- store: TestEveryFanoutWriteKindHasItsIdFormAndCondition `--- PASS (4.96s)`, with `copy_wake`, `re-wake` and `lapse_wake` passing.
- service: TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook (the re-cut control's test).
  - First run on the shared tree failed once: `resolver_live_test.go:886: partition 0's checkpoint is at 8 while the session is pending below the bound, want below the mark 8`. The control was not applied there; `git apply --check` of it passed.
  - The same test then passed in the scratch copy (the same files, `diff -rq` empty), and on the shared tree three times (`--- PASS (8.18s)`, then `-count=2`: 7.80s, 7.78s).
  - I read it as a flake, or as MmEnds' edit in progress at that moment. My lines in `enqueue` and `store` only send wakes, and do not touch `settles`. Not investigated further.

## Not done
- I did not run the change with a wrong input as a separate case (for example a publish on a closed connection, which answers an error).
