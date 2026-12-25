# Report: verify the joined part (2) and mark-step chain (INFRA-9512)

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512` (working copy `rxmllwpu` on `qpyrnunu`). No commits, no jj/git writes, no Bazel.
Scratch copy for control proofs: `/legion/scratch/tmp/impl9512/integrate.tRaP/repo/packages/envoy` (`cp -a` of the workspace's `packages/envoy`, run with `GOWORK=off`), and the pre-join tree `integrate.tRaP/pre` (`git archive 42510dbe packages/envoy`). Both were deleted at the end.

Status: done. Three controls re-cut and proved. Every listed test passes. One fix, test only and not caused by the join (Fix 1, approved by Main). The joined production code needed no fix. 618 of 618 controls apply; vet and gofmt print nothing.

## Log
- Read brief-common, brief-integrate, report-mm-pending, the mark-step reports' lines on the three controls.
- `git apply --check` at the start: `pending-absence-retires` fails on `scan/routed.go:232` (the pending hold moved to `dispatchAbsence` in `scan/marks_absence.go`); `pending-stored` hold.go hunk applies at offset 11, partition.go hunk fails (the `Partition` literal is at line 273 now, followed by `p.marks = newMarksLoop(p, cfg.Marks)`); `mm-vmail-stop-delivery` fails on `partition.go:1581` (`owedOf` now skips a held session's writes, part (2)).
- Re-cut (each written from a `diff -u` of the edited scratch file against its original, then the scratch file restored; each passes `git apply --check` on the workspace and on the scratch copy):
  - `pending-absence-retires`: now patches `scan/marks_absence.go` `dispatchAbsence`'s absence branch (`@@ -52,10 +52,7 @@`), deleting the `if _, pending := p.pending[w.Session]; pending { requeue; continue }` block. Header's command gains `-parallel 1`.
  - `pending-stored`: hold.go hunk now `@@ -754,3 +754,6 @@` (end of `rederiveContext`), partition.go hunk `@@ -273,7 +273,7 @@` with the new trailing context `p.marks = newMarksLoop(p, cfg.Marks)`. Same change as before (`pending: keptPending`, a package-level map). Header's command gains `-parallel 1`.
  - `mm-vmail-stop-delivery`: `owedOf` now begins with `if w.Kind != WriteCopy && w.Kind != WriteMarker { continue }` and then skips a held session's writes; the control folds `|| p.marks.view(w.Session) != nil` into that first skip (`@@ -1604,7 +1604,7 @@`), so a marked session's copies and markers are dropped as before.
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...`: no output, exit 0 (before any edit). `gofmt -l packages/envoy/internal/fanout/`: no output.
- Service tests, first run (workspace, one process, `-parallel 1 -count=1 -timeout 600s -v`): `TestTheHoldSurvivesARestartAndATakeover` PASS 12.00s; `TestQueuedWritesEnterTheHoldWhenItsCauseBegins` PASS 26.96s (subtests 13.16s, 13.80s); `TestAHookRegisteredTwiceFailsTheServicesStart` PASS 5.49s; `TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook` FAIL 10.72s: `resolver_live_test.go:993: the batch-bound hook was called with [ses_pending_0 ses_pending_0], want only the first view's [ses_pending_0]`.
- The pending test alone again: PASS 9.89s. Then 15 more runs in the scratch copy with debug logs (scratch only: a log line in `settles` when the bound is reached and one in `decideNext` with each source's seq, subject and window): 15 of 15 PASS (7.0–10.2 s). One failure in 17 runs in total.

## Fix 1: the pending test's retire-end loop raced the owner's decision of the retiring head (test only, not caused by the join)
- Cause: after `context1.Retire()` the test's first `retire()` call (a turn on the partition's goroutine) can run before the owner has received and decided the retiring head. The retire step then sees ctx 1 still registered and publishes one more `notifications.envoy.retire.0` request. With the `again` view standing and the checkpoint at `again-1`, the window above the checkpoint then holds `again` (topic), the first retire request, the head and this extra request: 4 = `Batch`, so `settles` passes the view and calls the batch-bound hook a second time, and line 993 fails. Every piece of this is part (2)'s code (`Retire`, `settles`, the window), and `scan/hold.go` is byte-identical at the pre-join tree `lpytpuxk` (42510dbe) and at the head. The mark step adds no read to the run loop while `Config.Marks` is nil (`loadViews`/`readAges` return at once).
- Forced interleaving (scratch only): the test's `context1.Retire()` replaced by one turn that runs `context1.Retire()` and then `p.Retire(ctx, sid)`, the loop's first step. That is the race's own order with no timing left to chance.
  - Joined head (scratch copy, debug logs on): `DEBUG decide … seq=24 subject=notifications.envoy.retire.0 window="[21 22 23 24]"`, `DEBUG batch bound reached … seq=21 window="[21 22 23 24]" … reached=[ses_pending_0]`, then `resolver_live_test.go:1003: the batch-bound hook was called with [ses_pending_0 ses_pending_0], want only the first view's [ses_pending_0]`, `--- FAIL (8.00s)`.
  - Pre-join tree (`git archive 42510dbe packages/envoy` into scratch, same forcing): `resolver_live_test.go:998: the batch-bound hook was called with [ses_pending_0 ses_pending_0], want only the first view's [ses_pending_0]`, `--- FAIL (8.36s)`. So the race was already there before the join.
- Fix (Main approved; `packages/envoy/internal/fanout/service/resolver_live_test.go`, test only): after `context1.Retire()`, a `testwait.Until` waits, through `restartCaller.call`, until `p.State().Contexts[{context1.SID, context1.Ctx}]` is held and no longer `registered`. That check publishes nothing. The retire-end loop is unchanged after it. A two-line comment says why.
- Fixed test under the forced interleaving (one turn runs `context1.Retire()` and reads the heads view, which is the fixed test's first step): `resolver_live_test.go:974: FORCED: in the turn that saw the head land, the heads view holds ctx 1 (true) as "registered"`, window stays `[21 22 23]`, no bound reached, `--- PASS (8.17s)`.
- A first draft keyed the wait on `ctxN(1)`. That key is not the context id (the id is the scope hash `context1.Ctx`), so the wait passed at once on a missing key: the forced run logged status `""`. Replaced by `context1.SID`/`context1.Ctx` and a check that the key is held, before any workspace test run counted.
- Fixed pending test in the workspace, `-count=3`: PASS 7.48s, 6.89s, 7.83s (`ok … service 22.226s`).

## Controls proved (scratch copy, which matches the workspace's `packages/envoy/internal` apart from the old control files; each: `git apply --check` the workspace's patch, `git apply`, the header's test with `GOWORK=off … -parallel 1 -count=1 -v`, `git apply -R`)
- `pending-absence-retires` → `TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook` (fixed test): `resolver_live_test.go:883: the owner requested 1 retirements of the pending session's absent context, want none`, `--- FAIL (6.90s)`; reversed.
- `pending-stored` → same test (fixed): `resolver_live_test.go:930: testwait: TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook: gave up waiting for the restarted owner to request the absent context's retirement, the session not pending 30s before the test binary's deadline; last read: 1`, `--- FAIL (150.46s)` (the wait runs to the header's 180 s deadline less 30 s, as before the join); reversed.
- `mm-vmail-stop-delivery` → `TestAMarkStopsNoDelivery` (run with `-timeout 180s`; the header's command names none): `marks_step_live_test.go:36: testwait: TestAMarkStopsNoDelivery: gave up waiting for the copies in ses_delivery_0/573351f2…'s mailbox to number 2 30s before the test binary's deadline; last read: []` (then `rig_live_test.go:223: … gave up waiting for partition 0's run to end`), `--- FAIL (150.47s)`; reversed.
- `pending-skips-retire-hook` (not re-cut; re-proved because Fix 1 sits just before the wait it fails in) → the fixed pending test: `resolver_live_test.go:959: no turn of the partition took the test's call` (inside the retire-end loop's `retire()`, as before the fix, where it was line 949 in report-mm-pending), `--- FAIL (150.35s)`; reversed.
- After each proof: no `// Control ` line and no `keptPending` in any scratch Go file.

## The listed tests at the final tree (workspace, by name, one `go test` at a time, `-tags natslive -parallel 1 -count=1 -v`)
Service (`./internal/fanout/service/`):
| Test | Result |
|---|---|
| TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook | PASS 7.48s, 6.89s, 7.83s (`-count=3`, after Fix 1); before it: 1 FAIL in 17 runs (Fix 1) |
| TestQueuedWritesEnterTheHoldWhenItsCauseBegins | PASS 26.96s (subtests 13.16s, 13.80s) |
| TestTheHoldSurvivesARestartAndATakeover | PASS 12.00s |
| TestAHookRegisteredTwiceFailsTheServicesStart | PASS 5.49s |

Scan (`./internal/fanout/scan/`, one process, `ok … scan 89.923s`):
| Test | Result |
|---|---|
| TestThePartitionCopiesNothingPastAnUnstoredConfirmation | PASS 6.74s |
| TestAnOwnerRequestsTheRetirementOfAContextAbsentPastTheLimit | PASS 11.79s (subtest 7.11s) |
| TestAMarkStopsNoDelivery | PASS 5.02s |
| TestTheMarkStepCallsSetPendingAndEndPending | PASS 8.61s |
| TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext | PASS (subtests 6.45s, 18.75s, 7.97s, 8.31s) |
| TestAnInPlaceRecoveryKeepsTheMarkedSessions | PASS 6.84s |
| TestATakeoverReadsRetainedPresenceBeforeDecidingALapse | PASS 9.41s |
| TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry | does not exist (deferred to mm-ends; the `-run` pattern matched nothing for it) |

`TestQueuedWritesEnterTheHoldWhenItsCauseBegins` takes 26.96 s as a whole, but no subtest is over 25 s. It is not a new test.

## Every control applies
- `git apply --check` on each `packages/envoy/internal/fanout/controls/*.patch` in the workspace (after the three re-cuts): `618 of 618 apply`.

## Files changed (workspace)
- `packages/envoy/internal/fanout/controls/pending-absence-retires.patch`: re-cut onto `scan/marks_absence.go` (`dispatchAbsence`); header command gains `-parallel 1`.
- `packages/envoy/internal/fanout/controls/pending-stored.patch`: new hunk positions and partition.go context; header command gains `-parallel 1`.
- `packages/envoy/internal/fanout/controls/mm-vmail-stop-delivery.patch`: re-cut onto `owedOf`'s first skip.
- `packages/envoy/internal/fanout/service/resolver_live_test.go`: Fix 1 (test only): wait, without publishing, until the heads view holds ctx 1 retired before the retire-end loop.
- No production Go file changed: the joined code needed no fix.

## Other test the conflicts touched
- `controls/successor-from-durable.patch` was the one control both chains changed (the mark step's re-cut was kept). Its test, `TestASuccessorResetsBothReadersToTheCheckpointAndTakesBothWrites`, run with `go -C packages/envoy test -p 1 -tags natslive -parallel 1 -count=1 -timeout 300s -v -run '^TestASuccessorResetsBothReadersToTheCheckpointAndTakesBothWrites$' ./internal/fanout/scan/ ./internal/fanout/router/`: scan PASS 6.50s, router PASS 9.32s.
- No test file had a conflict (the conflicts were in `scan/scan.go`, `scan/partition.go`, `scan/routed.go`). `store/heads.go` was changed by both chains and merged without conflict.

## Final checks (final tree, no control applied)
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...`: no output, exit 0.
- `gofmt -l packages/envoy/internal/fanout/`: no output, exit 0.
- `git apply --check` on each of `packages/envoy/internal/fanout/controls/*.patch`: `618 of 618 apply`.
- No `// Control ` line and no `keptPending` in any Go file under `packages/envoy/internal/fanout`.

## Readings of the joined code (no change made)
- A queued absence request of a session that part (2) holds pending (`p.pending`) now goes through `dispatchAbsence`'s queued path. So it is dropped once the core no longer owes it (`AbsenceRetirementOwed`). Before the join, part (2) put it back in the queue on every check. Both pending controls and the pending test pass with this. It is the mark step's rule for queued requests, which the join applies to part (2)'s held requests too.
- Part (2)'s pending hold now applies only to requests of origin absence. A request of an end (b) or a move back of a pending session publishes at once. That is what the caller's resolution put in place (the hold is in the absence branch).
- Not wired in this join, and not needed by any test here: the marks loop's `Holds` and `Pending` seams default to `noHolds` and `RecordingPendingSeam` unless `MarksLoopConfig` names them. Part (2)'s `settles` calls only `Config.BatchBoundReached` (the replica's hook), not the mark step's `Partition.BatchBoundReached`. The service sets no `Config.Marks`, since it refuses `ENVOY_FANOUT_MARKS=on` in this release.

## Departures and limits
- `mm-vmail-stop-delivery`'s header command names no `-timeout`; the proof ran with `-timeout 180s` so the failing wait ends in 150 s.
- `TestADrainCatchesUpBeforeItsSessionLeavesTheHold` (part (2)'s drain test, 400–500 s) was not run: it is not on the brief's list, and it is far over the pod's test size.
- The three other service tests ran once, before Fix 1. Fix 1 changes only the pending test's body.
