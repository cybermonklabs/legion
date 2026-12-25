# Report: block mm-apply, third worker (MmApply3): seven tests in new files — DONE

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel.
Scratch: `/legion/scratch/tmp/impl9512/mmapply3.FlxO` (`ctl.sh`: `sync` copies the workspace's packages/envoy
into `repo/`, `save`/`make` cut a control from an edit of the copy, `prove` applies a control in the copy, runs
its test there with `GOWORK=off`, and reverses it; logs `prove-<name>.log`). Controls are proven in that copy, so
no control of mine is ever applied to the shared workspace, where MmApply2 proves its own.

## Files
- `scan/marks_put_live_test.go` (new): the scripted marks store (`MarksHooks.MarkStore` wrapper answering a
  session's first put and each resend as a script says, logging write/again/read), TestATimedOutPutIsSettledOnlyByItsAnswer,
  TestAWriteThatLandsAfterTheBatchBoundSetsTheView, TestAnUnavailableMarksStoreStopsNoPartition.
- `scan/marks_block_live_test.go` (new): direct-get planting helpers, TestEveryArmReadsAMarkSourcesBlock (scan),
  TestAMarkSourceFromADirectGetIsWithheld, TestAMarkThroughTheServiceImportApplies.
- `router/marks_live_test.go` (new): router marks helpers, TestARoutedOwnerAppliesAMark, TestEveryArmReadsAMarkSourcesBlock (router).
- `router/export_test.go` (new): `(*Owner).MarksGate()` for the tests' gate wait.
- `router/route.go`: `concerns` routes a `protocol.ClassMark` source to its session's partition (the router routed
  no mark before, so a routed owner never saw one); `router/router.go`: the package doc names the mark.

## Code change asked of MmApply2 (done by MmApply2)
- `scan/marks_apply.go` `writePendingEnd`: on a lost settlement, read the record and apply the owner's stored end
  over it (`marks.ApplyEnd`), write that at the read revision through `put`, then the stored case's answers. Red
  before it (TestATimedOutPutIsSettledOnlyByItsAnswer, pending-end row):
  `marks_put_live_test.go:446: an end over a written-back pending view, lost to the deposed create: the mark is answered {... Applied:0x1480ec170280 ... Ended:<nil>}, want ended by the owner's end (a) at N 1`
  and `:449: ... the record is {... Ended:<nil> ... Term:{Counter:1 StreamID:FANOUT-DEPOSED}} (found true), want the deposed create ended by the stored end (a)`.

## Tests (pod, `-tags natslive -parallel 1 -count=1 -v`, by name)
| Test | Red first | Pass |
| --- | --- | --- |
| TestATimedOutPutIsSettledOnlyByItsAnswer | pending-end row (above), then controls | PASS 5.98s (copy) |
| TestAWriteThatLandsAfterTheBatchBoundSetsTheView | through its controls | PASS 9.59s |
| TestAnUnavailableMarksStoreStopsNoPartition | (no named control) | PASS 9.64s |
| TestEveryArmReadsAMarkSourcesBlock (scan) | through mm-vowner-mark-no-block | PASS 6.47s |
| TestARoutedOwnerAppliesAMark (router) | `marks_live_test.go:234: testwait: ... gave up waiting for fan-out's answer to the mark 0000000000000000000000000000b001 of ses_routed_0` (router routed no mark) | PASS 6.06s |

(kept current below)

## Controls (each: `git apply --check` on the workspace and the copy, applied in the copy, its test run there and failing, `git apply -R`)
| Control | Test | Failing line |
| --- | --- | --- |
| mm-vcopy-timeout-leader-read (new) | TestATimedOutPutIsSettledOnlyByItsAnswer | `marks_put_live_test.go:403: a resend acknowledged: after the first put the step asked [read read write] of the store, want [again]` (and the 10071, full, held-back/refused/timeout/10164 and end (m) rows) |
| mm-vcopy-resend-forever (new) | TestATimedOutPutIsSettledOnlyByItsAnswer | `marks_put_live_test.go:377: testwait: TestATimedOutPutIsSettledOnlyByItsAnswer: gave up waiting for an answer to each mark but the one whose resends never settle 30s before the test binary's deadline; last read: map[...]` (the later-record, end (m) and pending-end rows never answered) |
| mm-vmail-bound-read-reverts (new) | TestAWriteThatLandsAfterTheBatchBoundSetsTheView | `marks_put_live_test.go:582: after the bound: the view of ses_held_past_bound_0 is pending on marks.NotPending, want its own put still in flight` (and `:562` the bound's extra read) |
| mm-vmail-revert-at-bound (new) | TestAWriteThatLandsAfterTheBatchBoundSetsTheView | `marks_put_live_test.go:582: after the bound: the view of ses_held_past_bound_0 is pending on marks.NotPending, want its own put still in flight` |
| merge-state-unrouted (INFRA-8633's, re-cut: my route.go edit moved its line) | TestTheRouterSendsAMergeStateCopyOnlyToItsSessionsPartition (router, its header's command) | `router_live_test.go:795: once the named session's direct mail is copied: the mailbox of ses_merge_0 in 1 holds copies of the sources [16], want [15 16]`; without it `--- PASS (6.13s)` |
| mm-vowner-mark-no-block (new; partition.go `decide` and store/backfill.go `readSources` use `OnWriterLane`) | TestEveryArmReadsAMarkSourcesBlock (scan) | `marks_block_live_test.go:204: the live step: the owner's mark at 10 is decided {... Reason:protocol: no reader read the header block of a mark source ...}, want its mark with no refusal`, `:225: the backfill: ... is read no header block at the leader`, `:246: the rebuild: the owner's mark at 10 is decided {... no reader read the header block ...}` |
| mm-vowner-mark-no-block | TestEveryArmReadsAMarkSourcesBlock (router) | `marks_live_test.go:357: the live step: the owner's mark at 11 is decided {Arm:router ... Reason:protocol: no reader read the header block of a mark source ...}`, `:374: the backfill: ... read no header block`, `:406: the rebuild: ...` |

## Later test results (copy of the tree, `GOWORK=off`, `-tags natslive -parallel 1 -count=1 -v`, by name)
- TestATimedOutPutIsSettledOnlyByItsAnswer: `--- PASS (6.72s)` after its edits.
- TestAWriteThatLandsAfterTheBatchBoundSetsTheView: `--- PASS (9.51s)`. I fixed a race in my own test first: it read the record before the put had landed (`marks_put_live_test.go:560: ... no record stands`). It now waits until the put has landed before it calls the bound.
- TestAnUnavailableMarksStoreStopsNoPartition: `--- PASS (9.64s)`.
- TestEveryArmReadsAMarkSourcesBlock: scan `--- PASS (6.46s)`, router `--- PASS (9.14s)`.
- TestAMarkSourceFromADirectGetIsWithheld: `--- PASS (7.11s)`.
- TestAMarkThroughTheServiceImportApplies: `--- PASS (4.98s)`.
- TestARoutedOwnerAppliesAMark: `--- PASS (6.06s)`.
- One router run failed once on its own planting (`gave up waiting for MARK_HELD to store the message planted`): a core publish right after the stream is created can be dropped. `plantMark` in both files now sends again every half second until the message is stored.

## Checks at the end (workspace)
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...`: no output.
- `gofmt -l` on my six files: no output.
- `git apply --check` passes for all six of my patches; none is applied to the workspace.

## STOPPED HERE (request budget). What remains
1. Four controls for TestAMarkSourceFromADirectGetIsWithheld are not written yet:
   - mm-vowner-mark-past-empty-line: in protocol/marks.go `markRefusal`, cut the block at its first `\r\n\r\n` before `CheckStoredHeaderBlock`. Expected to fail the row "an answer whose block hides the four headers past an empty line".
   - mm-vowner-mark-skip-id: in `markRefusal`, drop the Nats-Msg-Id / publication_id comparison. Expected to fail the rows "a no_hdr direct get's answer" and "a Nats-Msg-Id that is not the publication_id".
   - mm-vowner-mark-direct-get-headers: in listenerwire/stored_header_block.go `CheckStoredHeaderBlock`, drop the `directGetHeader` case, and add the four headers to protocol/marks.go `markReaderHeaders`. Expected to fail the row "a direct get's answer".
   - mm-vowner-mark-no-key-rule: in `CheckStoredHeaderBlock`, drop the `!slices.Contains(allowed, ...)` case. Expected to fail the row "a Nats-Expected-Stream beside the Nats-Msg-Id".
   For each: `ctl.sh save` is done (originals are in `orig/`). Edit the copy, run `ctl.sh make <name> h-<name>.txt <relpaths>` (the header file still has to be written), then `ctl.sh prove <name> ./internal/fanout/scan/ '^TestAMarkSourceFromADirectGetIsWithheld$' 60s`.
2. These tests have no named control and passed on their first run, so no red has been shown for them yet:
   - TestAnUnavailableMarksStoreStopsNoPartition. Suggested one-off mutation in the copy: in `put`, a first HeldBack or Unknown returns `refused`.
   - TestAMarkThroughTheServiceImportApplies. Suggested one-off mutation: an empty `markReaderHeaders`.
   - TestAWriteThatLandsAfterTheBatchBoundSetsTheView and the scan half of TestEveryArmReadsAMarkSourcesBlock already fail through their controls.
   - The router half of TestEveryArmReadsAMarkSourcesBlock fails through mm-vowner-mark-no-block. Its red without my route.go fix was not run; TestARoutedOwnerAppliesAMark showed that red.
3. Run every test once more by name in the shared workspace at the end, outside MmApply2's control windows. Most passes above ran in the scratch copy, because MmApply2 applies controls to `scan/` files in the workspace.

## Departures and observations
- Tests are grouped by theme in four new test files, not one file per test, and the router test file adds `router/export_test.go`.
- TestEveryArmReadsAMarkSourcesBlock, backfill row: the core's backfill ignores mark sources (`protocol/backfill.go` `default: continue`), so the row can only show that the stored block is read again. It records the stream message get at the proxy and compares its block byte for byte. The live and rebuild rows assert the core's decision through `Config.OnDecided`.
- Observation for MmApply2 and Main: an activation rebuild re-decides a mark before `Start` starts the start guard. So a replayed, already-applied mark gets a second answer, `refused: off`, keyed by the process key (`stepMark` → `offBeforeState`). No test of mine asserts on it.
- TestATimedOutPutIsSettledOnlyByItsAnswer: "the same for WriteEndedM" is covered by the written-back end (m) row, whose lost settlement then writes `EndMThenRefuse`.
- `router/route.go`: `concerns` now routes ClassMark. This moved the line of INFRA-8633's `merge-state-unrouted` control, which I re-cut and proved (see the table above).

## Continuation (after Main's message): remaining items
### The four controls for TestAMarkSourceFromADirectGetIsWithheld, each applied in the copy, failing its test, reversed
| Control | Edit | Failing line |
| --- | --- | --- |
| mm-vowner-mark-past-empty-line (new) | protocol/marks.go `markRefusal` judges the block up to its first empty line | `marks_block_live_test.go:307: an answer whose block hides the four headers past an empty line: the planted answer at 27 is decided {... Reason: ...}, want it withheld as no owner's mark` (and :314 answered applied, :318 record, :321 copy) |
| mm-vowner-mark-skip-id (new) | `markRefusal` skips the Nats-Msg-Id = publication_id rule | `marks_block_live_test.go:307: a no_hdr direct get's answer: the planted answer at 29 is decided {... Reason: ...}, want it withheld` and the same for `a Nats-Msg-Id that is not the publication_id` at 30 |
| mm-vowner-mark-direct-get-headers (new) | listenerwire `CheckStoredHeaderBlock` drops its direct-get rule, `markReaderHeaders` admits the four headers | `marks_block_live_test.go:307: a direct get's answer: the planted answer at 26 is decided {... Reason: ...}, want it withheld as no owner's mark` (and :314/:318/:321) |
| mm-vowner-mark-no-key-rule (new) | `CheckStoredHeaderBlock` drops its key rule | `marks_block_live_test.go:307: a Nats-Expected-Stream beside the Nats-Msg-Id: the planted answer at 31 is decided {... Reason: ...}, want it withheld as no owner's mark` (and :314/:318/:321) |
The bare-LF row has no named control; under every control above it stays withheld.

### Reds by a one-off mutation (no named control), each in the copy, restored at once (copy file equal to the workspace's again)
- TestAnUnavailableMarksStoreStopsNoPartition, with `put` settling a first HeldBack or Unknown answer as refused:
  `marks_put_live_test.go:678: testwait: TestAnUnavailableMarksStoreStopsNoPartition: gave up waiting for each mark's put to be sent again 30s before the test binary's deadline; last read: false`.
- TestAMarkThroughTheServiceImportApplies, with `markReaderHeaders` empty (a reader rule that admits not even the owner's Nats-Msg-Id the service import's mark is stored with):
  `marks_block_live_test.go:345: testwait: TestAMarkThroughTheServiceImportApplies: gave up waiting for fan-out's answer to the mark 7ba9e2ee86e239dc36d0e70672e9e9f1 of ses_imported_0 30s before the test binary's deadline`.

### Final by-name runs in the shared workspace (no `// Control ` line in scan, router, protocol, store or listenerwire before and after each run)
- scan, one process, `go -C packages/envoy test -tags natslive -parallel 1 -count=1 -timeout 300s -v -run '^(TestATimedOutPutIsSettledOnlyByItsAnswer|TestAWriteThatLandsAfterTheBatchBoundSetsTheView|TestAnUnavailableMarksStoreStopsNoPartition|TestEveryArmReadsAMarkSourcesBlock|TestAMarkSourceFromADirectGetIsWithheld|TestAMarkThroughTheServiceImportApplies)$' ./internal/fanout/scan/`:
  `--- PASS: TestEveryArmReadsAMarkSourcesBlock (6.44s)`, `--- PASS: TestAnUnavailableMarksStoreStopsNoPartition (8.85s)`, `--- PASS: TestAWriteThatLandsAfterTheBatchBoundSetsTheView (10.25s)`, `--- PASS: TestATimedOutPutIsSettledOnlyByItsAnswer (6.67s)`, `--- PASS: TestAMarkThroughTheServiceImportApplies (4.75s)`, `--- PASS: TestAMarkSourceFromADirectGetIsWithheld (6.32s)`, `ok ... scan 43.305s`.
- router, one process, `-run '^(TestARoutedOwnerAppliesAMark|TestEveryArmReadsAMarkSourcesBlock|TestTheRouterSendsAMergeStateCopyOnlyToItsSessionsPartition)$' ./internal/fanout/router/`:
  `--- PASS: TestTheRouterSendsAMergeStateCopyOnlyToItsSessionsPartition (5.76s)`, `--- PASS: TestARoutedOwnerAppliesAMark (6.04s)`, `--- PASS: TestEveryArmReadsAMarkSourcesBlock (7.26s)`, `ok ... router 19.091s`.
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...`: no output. `gofmt -l` on my six files: no output.
- `git apply --check` passes for all ten patches I wrote or re-cut; none is applied.

## Second assignment (Main): three more tests and their controls
Files (new): `scan/marks_handled_live_test.go` (TestATakeoverAnswersAMarkFromPositionsWrittenBeforeItsCheckpoint,
TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint; helpers `handledAt`, `positionWriterOf`, `positionsSeq`, `wakeLog`),
`scan/marks_presence_live_test.go` (TestATakeoverReadsRetainedPresenceBeforeDecidingALapse). No code change was needed.

Runs (copy, `-tags natslive -parallel 1 -count=1 -v`, by name): TestATakeoverAnswersAMarkFromPositionsWrittenBeforeItsCheckpoint `--- PASS (8.11s)`,
TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint `--- PASS (9.83s)`, TestATakeoverReadsRetainedPresenceBeforeDecidingALapse `--- PASS (10.08s)`.
Workspace (no `// Control ` line before the run): TestATakeoverAnswersAMarkFromPositionsWrittenBeforeItsCheckpoint `--- PASS (7.62s)`; TestATakeoverReadsRetainedPresenceBeforeDecidingALapse `--- PASS (9.68s)`, TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint `--- PASS (9.89s)`, `ok ... scan 27.221s`; `go vet -tags natslive ./internal/fanout/...` and `gofmt -l` on both files: no output; no `// Control ` line after the run.

Controls (new, each applied in the copy, failing its test, reversed; all four `git apply --check` on the workspace):
| Control | Test | Failing line |
| --- | --- | --- |
| mm-apply-handled-no-replay (Start passes no `WithHandled`) | TestATakeoverAnswersAMarkFromPositionsWrittenBeforeItsCheckpoint | `marks_handled_live_test.go:96: the owner holds its agent awake, want frozen: each context is handled to its last copy below P` (and :93, no applied answer with the handled positions) |
| mm-apply-handled-replay-counts (store/readers.go `take` feeds replayed deliveries as live ones) | TestATakeoverAnswersAMarkFromPositionsWrittenBeforeItsCheckpoint | `marks_handled_live_test.go:99: B counted 2 receipts, 0 refused and 0 delivered again for the positions its predecessor's checkpoint passed, want none` |
| mm-apply-oldest-not-read (readAges settles the age with NoneWaiting and no mailbox read) | TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint | `marks_handled_live_test.go:222: testwait: ... gave up waiting for a restart: the re-wake of ses_waiting_0 ...; last read: {... OldestSeq:0 ...}` |
| mm-apply-presence-takeover-skips-retained (Start keeps the checkpoint's presence position) | TestATakeoverReadsRetainedPresenceBeforeDecidingALapse | `marks_presence_live_test.go:85: B decided the lapse [{... PresenceRev:0 WakeKind:lapse}] of ses_lone_0 before its presence put expired` (and :95, :98) |

Departures and readings:
- "No age read stays pending" (TestATakeover…) is not asserted directly: `protocol.Partition.CopyAges` is not reachable from a scan test (no seam). The answer's handled positions and the freeze, which mm-apply-handled-no-replay breaks, stand for it.
- "m1 to m3 for one context and m4 for another": the session's direct mail copies into both of its contexts, so each context holds three copies and is handled to its own last one.
- The takeover test's owner B and the presence test's owner B run on a `clocktest.Fake`. The restore of envoy_session_positions is read at B's bucket check, so that wait moves B's clock forward. A control run that waits long without moving it can see B's liveness age out (seen under mm-apply-handled-no-replay, after its failing lines).
- TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint: "a restart" is the same holder activating again after the stop, and "a takeover" is another holder. Both rows share one world, one after the other. The first re-wake comes once the age read answers, since an activation starts with no last wake. The owner's clock then moves two hours with no wake of the session whose copy was handled.
- Presence lapse: the core weighs a put's age on the owner's clock against the put's stored time. So the test sets B's clock just before, then just after, the lone put's expiry. The second session's later instance was put 1.5 s after its first, so that instance still stands at that point.
