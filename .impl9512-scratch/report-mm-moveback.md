# Report: block mm-moveback (INFRA-9512) — third turn done; open item: Gazelle (caller)

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel.
Scratch: `/legion/scratch/tmp/impl9512/mmmoveback.EqdE` (`repo/` a copy of packages/envoy, `ctl.sh` the control
helper as MmEndsB's; logs `red*.log`, `green*.log`, `run-*.log`, `prove-<name>.log`). Controls are proven in the copy.

## Files
- `scan/marks_moveback.go` (new): `(*Partition).RetireEnd`, the hook's body, and the loop's job `retireEnd`,
  `retireOver`, `storedRetired`, `storeEndAnswer`.
- `scan/marks_loop.go` (one field added): `marksLoop.retires map[string]*retireJob`.
- `scan/hold.go` (Main's option (a)): `Partition.Retire` publishes a loss-mark context's request; doc.
- `service/moveback.go` (new): `MoveBackHandler(ctx, req, ops MoveOps)`.
- `fanouttest/retire.go` (new): `RetireStep` (`NewRetireStep(&cfg)`, `Retire`, `Call`, `AwaitDone`, `RequireNotDone`).
- Tests (new): `scan/marks_moveback_live_test.go`, `scan/marks_moveback_restart_live_test.go`,
  `service/moveback_test.go`; row added to `scan/marks_recovery_live_test.go`'s
  TestAnInPlaceRecoveryKeepsTheMarkedSessions (a fifth session, `retiring`, its mark's write held across the
  rebuild; imports listenerwire).
- Controls (new): `mm-vmail-moveback-absence-guard`, `mm-vmail-m-from-core-status`, `mm-vmail-retire-past-pending`,
  `mm-vmail-retire-requests-held`, `mm-vmail-end-m-on-arrival`, `mm-vmail-done-before-answer`,
  `mm-vmail-mark-after-retire` (marks/mark.go), `mm-vmail-deposed-create-stands`, `mm-vmail-fifth-no-fence`,
  `mm-vmail-fence-create-only` (marks/mark.go), `mm-vmail-c-from-owner-retirement` (marks/endc.go),
  `mm-vmail-retire-done-early`, `mm-vmail-retire-no-wake`, `mm-vmail-hook-before-settle`,
  `mm-vmail-retire-waits-writeback`, `mm-vmail-hook-no-cas`, `mm-vmail-fence-takeover-only` (re-cut in the third
  turn on Main's answer: the patch adds the activation's kind across store/contender.go, store/owner.go and
  scan/marks_moveback.go, a takeover where the owner key named another replica before this owner's term, a start
  otherwise), `mm-vmail-hook-restart-as-inflight` (marks_moveback.go), `mm-moveback-unmarked-writes-end` (third
  turn); re-cut `pending-blocks-retire-requests`
  (INFRA-8633's, moved by the hold.go edit; header kept). Proofs of the second-turn controls: see "Controls".

## Decisions
- Main (01:2xZ): option (a): change the one condition in `scan/hold.go`'s `Partition.Retire` so a loss-mark
  context (core status `unknown`, protocol.StatusLost) has its retirement request published too, as spec v19
  component 4 says: "For each context of the session, the owning partition publishes the context's retirement
  request through `store.Owner.RequestRetirement`, checking its current head revision but not applying the
  ordinary absence guard on core status. A stored wire-registered head that carries `Lost` is eligible too."
  Built as two lines in that block: the guard admits `StatusLost`, and only a registered context keeps the hook
  uncalled (`registered = registered || st.Status == Registered`), since the block's
  TestRetireDecidesFromLeaderReadStoredRetirements needs the hook called "while the core's status is unknown";
  the doc comment of Retire says so. Red on the old condition:
  `marks_moveback_live_test.go:417: retire requested map[], want the loss-mark context's retirement`
  (`--- FAIL: TestRetireRequestsALossMarkContextsRetirement (5.56s)`).
- `MoveBackHandler` lives in `service/moveback.go`, not `scan/marks_moveback.go` as the block places it: its
  signature takes `service.MoveOps`, and `service` imports `scan`, so `scan` cannot name that type;
  `RegisterMoveBack(MoveBackHandler)` (mm-service) needs it in `service`. Its test
  TestTheMoveBackHandlerAnswersNotDoneUntilRetireIsDone is a plain unit test in `service` (no NATS) over a scripted
  MoveOps; TestRetireEndsTheMarkBeforeItAnswersDone drives the handler over a real partition through RetireStep.
- The hook is asynchronous: RetireEnd, on the partition's goroutine, starts a job of the marks loop and answers
  not done; a later call answers the finished job's outcome once. The ends step's helpers (`endHeads`,
  `sessionContexts`) wait on the partition's goroutine, so a synchronous hook would deadlock. RetireEnd also
  waits while the session's mark job runs (`l.jobs[sid]`), so no applied answer follows retire's done.
- The hook reports done only once leader reads of each stored head of the session's contexts (heads view) show it
  retired or collected (`storedRetired`); a read that fails or does not decode leaves it not done.
- `ApplyEnd` answers nothing for `marks.Retire{}` over an ended record, so the re-store of an ended (m) record's
  answer is the hook's (`retireOver`), built from the record (echo binding, N = Ended.N, ended m), id
  `marks.EndAnswerID(key, sid, lane, N, UnkeyedEnd{m, binding})`, the same id and body as a first store.
  The answer is published with its error checked (`storeEndAnswer`), not by `marksLoop.publish`, which drops errors.
- With ENVOY_FANOUT_MARKS off RetireEnd answers done (no mark applies); a gate answering Off for absent buckets is
  done, any other Off or Held not done.
- In scan tests the marks loop's pending seam is a RecordingPendingSeam (part (2)'s `SetPending` is not engaged);
  TestRetireWaitsForAPendingMarksOutcome wires part (2)'s real seam (`ownerSeam`) so "the pending view holding
  none of them" is part (2)'s view too.

## Tests (pass lines; shared tree unless "copy")
| Test | Red | Pass |
| --- | --- | --- |
| TestRetireEndsTheMarkBeforeItAnswersDone | stub hook: `:182: at the handler's first done: the record ... Ended:<nil>`; controls below | PASS 7.18s |
| TestAMarkBetweenRetiresPublishAndItsLandingIsEndedM | mm-vmail-end-m-on-arrival | PASS 6.99s |
| TestAMoveBackNeverEndsAMarkByC | stub hook: `:230: ... the record ... standing`, lane `[]` | PASS 7.40s |
| TestRetireOfAnUnmarkedSessionIsDoneWithNoEnd | (passes on the stub too; no named control) | PASS 6.08s |
| TestAMarkAfterRetireIsRefusedNotOwner | control mm-vmail-mark-after-retire (to write) | PASS 9.08s |
| TestRetireWithAFullStoreIsNotDone | stub hook: `:305: while envoy_session_marks is full: retire ... answered done` | PASS 9.74s |
| TestRetireStoresTheAnswerAgainAfterACrash | stub: `:333`; mm-vmail-done-before-answer | PASS 12.42s |
| TestRetireWaitsForAPendingMarksOutcome | stub: `:380`; mm-vmail-retire-past-pending, -requests-held | PASS 16.49s (shared); 14.64s with part (2)'s seam (copy) |
| TestRetireRequestsALossMarkContextsRetirement | old hold.go condition `:417` | PASS 13.92s |
| TestRetireDecidesFromLeaderReadStoredRetirements | stub `:441`; mm-vmail-m-from-core-status | PASS 13.07s |
| TestTheMoveBackHandlerAnswersNotDoneUntilRetireIsDone | mutation `err == nil \|\| done`: `moveback_test.go:56: call 0 ... want retire not_done` | PASS 0.00s (copy) |

## Controls (each applied in the copy, its test run, reversed)
| Control | Test | Failing line |
| --- | --- | --- |
| mm-vmail-moveback-absence-guard | TestRetireRequestsALossMarkContextsRetirement | `marks_moveback_live_test.go:437: retire requested map[], want the loss-mark context's retirement` (15.39s) |
| mm-vmail-m-from-core-status | TestRetireDecidesFromLeaderReadStoredRetirements | `:487: the core's status retired while the stored head reads registered: retire of ses_moveback_core_0 answered done, want not done` (22.78s) |
| mm-vmail-retire-past-pending | TestRetireWaitsForAPendingMarksOutcome | `:406: while the mark's put is held: retire of ses_moveback_pending_0 answered done, want not done` |
| mm-vmail-retire-requests-held | TestRetireWaitsForAPendingMarksOutcome | `:402: retire while the mark's put is held requested map[], want the context's retirement at once` |
| mm-vmail-end-m-on-arrival | TestAMarkBetweenRetiresPublishAndItsLandingIsEndedM | `:219: once the retirement lands: the record of ses_moveback_between_0 is {... Ended:<nil> ...}, want it ended (m) at N 1` |
| mm-vmail-done-before-answer | TestRetireStoresTheAnswerAgainAfterACrash | `:355: on the successor: the owner's lane holds the end (m) answers [] ...` |
| pending-blocks-retire-requests (re-cut) | service TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook | `resolver_live_test.go:972: the retire step of the pending session published no retirement request` (13.28s) |
| mm-vmail-mark-after-retire | TestAMarkAfterRetireIsRefusedNotOwner | `marks_moveback_live_test.go:282: a first mark after retire is answered {... Applied:0x... Refused:<nil> ...}` and `:288` the retake applied (12.90s) |
| mm-vmail-retire-done-early | TestRetireEndsTheMarkBeforeItAnswersDone | `:186: at the handler's first done: the record of ses_moveback_done_0 is {... no Ended}` and the lane holds `[]` (10.93s) |
| mm-vmail-retire-no-wake | TestRetireEndsTheMarkBeforeItAnswersDone | `:186: at the handler's first done: the record ... standing`, the lane holds `[]` (12.66s) |
| mm-vmail-hook-before-settle | TestRetireWaitsForAnUnsettledSession | `marks_moveback_restart_live_test.go:111: while the reconcile is held: retire of ses_moveback_unsettled_0 answered done, want not done` (both first rows) and `:146: before the listing returns: retire of ses_moveback_restart_0 answered done` (CR42 row) (37.41s) |
| mm-vmail-c-from-owner-retirement | TestAnOwnersRetirementNeverEndsAMarkByCAfterATakeover | `:183: once its requested retirement landed the copy is {Record:0x... ...} (found true), want the standing mark's copy` (the copy ended (c)) (13.79s) |
| mm-vmail-deposed-create-stands | TestATakeoverDuringAMoveBackFencesTheDeposedWrite/a_deposed_create | `:494: a written-back create with no live head: the record ... (found false)`, `:497: the deposed create released after the retry: the record ... N:1 ... standing` (7.40s) |
| mm-vmail-fifth-no-fence | .../a_standing_record | `:512: a standing record with no live head: the record ... standing`, `:513: the record is at 4, want ended past the standing record's 4` (6.80s) |
| mm-vmail-fence-create-only | .../a_deposed_retake_of_a_kept_ended_record | `:547: a written-back retake with no live head: the record ...`, `:550: the deposed retake released after the retry: the record ... N:2 ... standing` (17.34s) |
| mm-vmail-retire-waits-writeback | TestRetireDecidesAWriteBacksPendingViewAtOnce | `:205: retire of ses_wb_first_0 before its hook's put landed answered false, context deadline exceeded` (the hook never decides; the later rows fail on the used-up deadline) |
| mm-vmail-hook-no-cas | TestRetireDecidesAWriteBacksPendingViewAtOnce | `:205: retire of ses_wb_first_0 before its hook's put landed answered true` (no write to hold); restart rows `:436: the deposed create after the hook's write: the deposed put answered <nil>, want refused` |
| mm-vmail-fence-takeover-only (second-turn cut, counter > 1; replaced) | TestRetireDecidesAWriteBacksPendingViewAtOnce/a_start's_written-back_views | `:205: retire of ses_wb_first_0 before its hook's put landed answered true, <nil>, want not done`; the restart rows passed under it, which Main ruled wrong, so it was re-cut by holder (third turn, below) |
| mm-vmail-hook-restart-as-inflight | .../set_again_from_pending_after_a_restart | retire never done: the row's wait in `RetireStep.AwaitDone` ran out its bound (40.2s, `retire.go:68`); the start and takeover rows pass under it |
| mm-vmail-retire-past-pending (second test) | TestAnInPlaceRecoveryKeepsTheMarkedSessions | `marks_recovery_live_test.go:206: retire of ses_recovered_retire_0 while its mark's write is held answered done after the rebuild` (11.81s) |

## Log
- Red phase against a stub `RetireEnd` that answered done (the code before this block's hook): see the table.
  TestAMarkBetweenRetiresPublishAndItsLandingIsEndedM failed then on the test itself (first step before the heads
  view held the context); fixed, its red is its control.
- `git apply --check` over controls/ at 01:4xZ: 767 patches, 1 fails, not mine:
  `mm-vcopy-cr27-reconciled-before-gen` (scan/marks_zero.go, written 01:40 by MmZero).
- The shared tree broke twice under other workers' half-written files (marks_absence_live_test.go,
  marks_restore_writeback_live_test.go, marks_removals_live_test.go); those runs went to the copy.

## Batch 2 (copy, 01:5xZ; full log `mmmoveback.EqdE/run-batch2.log`)
- TestRetireWaitsForAnUnsettledSession: PASS 66.53s; rows: the markcopy listing held 27.36s (OVER the 25 s
  rule), the listed session held before its read 22.01s, a restart while the old process's create is held
  (CR42) 17.16s. Red: not yet (its control mm-vmail-hook-before-settle is not written).
- TestAnOwnersRetirementNeverEndsAMarkByCAfterATakeover: PASS 13.08s. Red: not yet (control
  mm-vmail-c-from-owner-retirement not written).
- TestRetireDecidesAWriteBacksPendingViewAtOnce: FAIL 51.10s; rows: a takeover's written-back create PASS
  11.03s, set again from pending after a restart PASS 11.61s, after a second restart PASS 9.38s; a start's
  written-back views FAIL 19.08s at the test itself: `marks_moveback_restart_live_test.go:330:
  "cd9e..." names no context of a session` (copiedSources takes the context's name, not its id). Fixed after
  the run (`ctxN(1)`); NOT re-run. Red: not yet (its controls are not written).

## Second turn (shared tree, 02:0xZ)
- Worlds that take over now age liveness keys out in 3 s (`shortLiveness`).
- TestRetireWaitsForAnUnsettledSession: PASS 43.95s; rows 11.00s, 12.41s, 20.53s (all under 25 s)
  (`run-batch3.log`).
- TestRetireDecidesAWriteBacksPendingViewAtOnce: the `ctxN(1)` fix read the wrong mailbox (copiedSources
  derives an unowned context's id); the row now waits with `awaitMailboxCopies(t, cs[other], 1)`. PASS 49.15s;
  rows: a start's written-back views 19.16s, a takeover's written-back create 10.49s, set again from pending
  after a restart 9.08s, after a second restart 10.42s (`run-k.log`).
- TestATakeoverDuringAMoveBackFencesTheDeposedWrite (new): PASS 29.76s; rows: a deposed create 9.45s, a standing
  record 7.80s, a deposed retake of a kept ended record 12.51s (`run-gh.log`). The deposed owner is the first
  owner with its storage connection closed and its pinned connection open, so its held put lands when released.
- TestAnInPlaceRecoveryKeepsTheMarkedSessions with the retire row: first run failed on the row itself (the
  hand-stepped owner takes sources by a pull, not by Turn; `:147: gave up waiting for the heads view to hold
  ses_recovered_retire_0's retirement`); the retirement is now taken by `copyMailboxThrough`. PASS 20.55s
  (`run-h.log`).
- `git apply --check` over controls/ (02:1xZ): 800 patches, 1 fails, not mine: `mm-ends-one-reset-per-tail`
  (store/end_reader.go, MmEndsB's, edited 02:01).

- TestATakeoverDuringAMoveBackFencesTheDeposedWrite gained the hand-stepped row "a replay below the mark's source
  before the reconcile reaches the session" (the deposed owner's checkpoint held below P by part (2)'s real seam,
  the new owner stepped by hand, its reconcile held at BeforeReconcileSession: the replay at P answers not_owner
  with no write, the reconcile then writes the create back, the hook decides it at revision 0, the released
  deposed create refused). Full test PASS 52.64s; rows 16.07s, 14.01s, 12.02s, 10.53s (`run-g2.log`). Red of the
  new row: `mm-vmail-hook-no-cas` → `:608: the hook over the written-back create: the record ... (found false)`,
  `:612: the deposed create released after the hook answered done: the record ... standing` (11.98s).

## Final checks (shared tree, 02:3xZ, no control applied)
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...`: no output, exit 0.
- `gofmt -l` on every file I changed: no output.
- `git apply --check` over controls/: 819 patches, 2 fail, neither mine: `mm-ends-one-reset-per-tail`
  (store/end_reader.go, MmEndsB's, edited 02:01) and `mm-vmail-count-every-key` (scan/marks_stats.go, edited
  02:17 by another worker). No `// Control ` line left in a source file (the one grep hit,
  `internal/listenertest/control.go:138`, is a doc comment).
- Every control written in this block failed its named test in the copy and was reversed (tables above).

## Third turn (Main's three answers)
- TestRetireDecidesAWriteBacksPendingViewAtOnce's restart rows now restart the same replica (`fanout-a` at every
  activation), so none is a takeover.
- TestATakeoverDuringAMoveBackFencesTheDeposedWrite: the replay rows share `deposedCreate`, `handStepped`,
  `awaitWrittenBackByHand`, `retireByHand`; two rows added: "a replay ended under the owner's stored end before the
  reconcile reaches the session" (the replay answers ended (a) at N 1 with no write, the retirement lands after it,
  the reconcile writes the create back, the stored end (a) ends it at revision 0, version 1, and only then the hook
  is called: done, no end (m) answer, the record as the end (a) left it; the released deposed create refused) and
  "a deposed create landing only after the replay passed the mark's source" (the new owner run until its checkpoint
  passes P, the owner's retry not_owner, the record ended (m) at revision 0, the released create refused, the hook
  done). PASS 78.30s; rows 13.10s, 10.81s, 13.40s, 11.72s, 13.96s, 15.31s (`run-g3.log`).

- TestRetireDecidesAWriteBacksPendingViewAtOnce with same-holder restarts: PASS 62.79s; rows 20.75s, 13.75s,
  12.77s, 15.53s (`run-k2.log`).
- Controls proven in the copy (third turn), each reversed:
  - `mm-vmail-fence-takeover-only` (by holder) → TestRetireDecidesAWriteBacksPendingViewAtOnce's restart rows:
    `marks_moveback_restart_live_test.go:435: a create set again from pending: the record of ses_wb_again_create_0
    is {... (found false)}`, `:438: the deposed create after the hook's write: the deposed put answered <nil>, want
    refused for the subject's last sequence`, the same for the raise (`:445`) and the create over the tombstone
    (`:452`), in both the one-restart and the two-restart row.
  - `mm-moveback-unmarked-writes-end` → TestRetireOfAnUnmarkedSessionIsDoneWithNoEnd:
    `marks_moveback_live_test.go:252: after retire the record is {Owner:theorem-session Actor:control ...}`,
    `:255: after retire the copy is {Record:0x... ...}, want none` (7.66s).
  - `mm-vmail-deposed-create-stands` → the new row "a deposed create landing only after the replay passed the
    mark's source": `:625: the owner's retry once the replay passed the mark's source: the record ... (found
    false)`, `:628: the deposed create released after the replay passed its source: the record ... standing`
    (11.19s).
- Not proven by a control: the row "a replay ended under the owner's stored end" (no named control breaks it; the
  stored end (a)'s write over the written-back view is mm-ends').
- Final checks: `go vet -tags natslive ./internal/fanout/scan/` clean before the last runs; `gofmt -l` on my files
  prints nothing; `git apply --check` over controls/: 826 of 826 apply.

## What remains
1. Gazelle for the new Go files (caller): `scan/marks_moveback.go`, `scan/marks_moveback_live_test.go`,
   `scan/marks_moveback_restart_live_test.go`, `fanouttest/retire.go`, `service/moveback.go`,
   `service/moveback_test.go`.
