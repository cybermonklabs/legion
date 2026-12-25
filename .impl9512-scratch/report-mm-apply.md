# Report: block mm-apply (INFRA-9512, plan v56) — PARTIAL: store and protocol groundwork done; scan side not started

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write (controls only through
`git apply` / `git apply -R`, each reversed; none is left applied). No Bazel. Scratch:
`/legion/scratch/tmp/impl9512/mmapply.dVI4` (control helpers: `save.sh <relpath>` saves an original,
`mkcontrol.sh <name> <header> <relpath>...` diffs the edited workspace file against it, restores the original and writes
`controls/<name>.patch`, `prove.sh <name> <pkg> <regex> [timeout]` applies, runs the test by name, reverses, prints the
failing lines; header files `h-*.txt`).

## Scope (Main's answer)
Yes to all six gaps, as the block states: store/readers.go (+ reader tests), new store/start_guard.go, store/lane.go and
store/backfill.go for the reader rule, protocol/route.go and protocol/marks.go (ReadsHeaderBlock, withholding), router's new
test files and router/owner.go's call path, partition.go's Start and recoverInPlace; routed.go only a minimal edit calling a new
scan/marks_absence.go. Re-cut every control whose context moves. Drop nothing.

## Done (files changed)
- `store/readers.go`: `openReader(..., replayFrom, ...)` (0 = counting start); `reader.replayFrom`; `checkBucket` holds the
  position at max(at, from-1) and resets to replayFrom where set; `PresenceReader.appliedTail` gone, `CheckAbsence` calls
  `core.PresenceTailRead()` at each check; `PositionsOption`, `WithHandled()`, `ReadPositions(..., opts...)` (existing callers
  compile unchanged); `PositionReader.start/handled/resets/taken/replay`; `HandledPosition{Rev, MailboxSeq, MailboxStreamID}`;
  `Handled(sid, ctx)`; `HandledComplete(ctx)`; `take` keeps writes below S in `handled` only; `restart` clears `handled` at every
  reset whatever the identity.
- `store/readers_handled_live_test.go` (new): `TestTheHandledReplayKeepsTheCheckpoint`.
- `store/mailbox_reads.go` (new): `FirstWaitingCopy`, `mailboxFrame`. `store/mailbox_reads_live_test.go` (new):
  `TestFirstWaitingCopyPassesOverMarkers`.
- `store/start_guard.go` (new): `StartGuard`, `NewStartGuard(client, setting, clock, log)`, `Run`, `Answered`, `Refusing`.
  `store/start_guard_live_test.go` (new): `TestTheStartGuardRefusesUntilItsProbeAnswers`.
- `store/lane.go`: docs name `protocol.ReadsHeaderBlock`; `withBlock` hands a mark source on with no block where its read fails
  (no arm held). `store/backfill.go`: `OnWriterLane` → `ReadsHeaderBlock`. `store/restore_live_test.go`: the arm stand-in's
  `OnWriterLane` → `ReadsHeaderBlock`.
- `store/heads.go`: `scope` sets `protocol.Scope.Authority` (the verified decode).
- `protocol/eligibility.go`: `Scope.Authority *native.ContextAuthority` (departure 3).
- `protocol/route.go`: `ReadsHeaderBlock(cls)`.
- `protocol/marks.go`: `mark` withholds a source `markRefusal` refuses (nil block; `CheckStoredHeaderBlock` with Nats-Msg-Id
  alone; Nats-Msg-Id absent or not the body's publication_id) with `Unreadable` set, no write, view unchanged; an own put in flight
  keeps the view (the WriteMark is still emitted, so the step answers nothing). `markReaderHeaders`, `markRefusal`.
- `protocol/protocol.go`: `Source.HeaderBlock` doc only.
- `protocol/marks_live_test.go`: `markSource` carries a body, Nats-Msg-Id and its stored block; `TestClassifyNamesTheMarkSubject`
  uses it and gains three withheld rows (no block, a direct-get header, an id that is not the publication_id); run and passing.
- Controls written/re-cut (below).

## Tests (pod, `-tags natslive -parallel 1 -count=1`, by name)
- `TestTheHandledReplayKeepsTheCheckpoint` (store): red by compile (`undefined: store.WithHandled`); then
  `ok github.com/sjawhar/envoy/internal/fanout/store 4.813s`.
- `TestFirstWaitingCopyPassesOverMarkers` (store): red by compile (`undefined: store.FirstWaitingCopy`), then a real red
  (`native: frame refused: invalid_header Envoy-Frame-Request`, fixed); then `ok ... 3.572s`.
- `TestTheStartGuardRefusesUntilItsProbeAnswers` (store): red by compile (`undefined: store.StartGuard`); then `ok ... 7.945s`.
- INFRA-8633's store tests the reader/lane edits reach, one process: `TestABackfillDecidesALaneSourceOnItsRawHeaderBlock`,
  `TestARebuildAfterAMailboxRestoreDecidesALaneSourceOnItsRawHeaderBlock`, `TestTheReceiptSeriesCountsEachHandledWriteThatRaisesAPosition`,
  `TestEveryFanoutWriteKindHasItsIdFormAndCondition` → `ok github.com/sjawhar/envoy/internal/fanout/store 18.340s`.
- `go -C packages/envoy vet -tags natslive ./internal/fanout/protocol/`: no output (after every edit, the test file's included).
- Every protocol test by name, one process (the 52 names `go test -tags natslive -list '.*' ./internal/fanout/protocol/`
  gives): 52 `--- PASS`, `ok github.com/sjawhar/envoy/internal/fanout/protocol 0.160s`; among them
  `TestClassifyNamesTheMarkSubject` with its three new withheld rows, and every marks/markwakes/absence test that steps a mark
  source. The new rows' red: with the core's refusal switched off (a one-off mutation, restored at once, grep of it 0),
  `marks_live_test.go:153: a mark source with no block read decides [{Kind:mark ...}] (unreadable <nil>), pending
  marks.PendingOwnPut{}; want it withheld and the view unchanged` (and the same for the direct-get-header row and the id row).
- INFRA-8633's reader tests the readers.go edit reaches, scan then router (`-p 1`, one NATS test at a time):
  `TestASuccessorResetsBothReadersToTheCheckpointAndTakesBothWrites`, `TestAFirstStartReadsEveryPresenceAndCountsNoRetainedPosition`
  → `ok .../fanout/scan 12.355s`, `ok .../fanout/router 17.879s`.
- `gofmt -l` on store and protocol: no output.

## Controls (each: git apply --check, apply, named test failed, git apply -R)
| Control | Test | Failing line |
| --- | --- | --- |
| mm-apply-handled-position-regresses (new) | TestTheHandledReplayKeepsTheCheckpoint | `readers_handled_live_test.go:102: once the replay has passed S - 1 the reader's position is {... Seq:5}, want {... Seq:6}` |
| mm-apply-handled-kept (new) | TestTheHandledReplayKeepsTheCheckpoint | `readers_handled_live_test.go:133: testwait: ... gave up waiting for the reader's reset after the recovery under its identity, which lost a key ...; last read: true` |
| mm-apply-oldest-takes-marker (new) | TestFirstWaitingCopyPassesOverMarkers | `mailbox_reads_live_test.go:64: with markers alone up to the tail the read answers protocol.WaitingCopy{Seq:0x2, ...}, want NoneWaiting` (and :68, :89) |
| mm-vmail-probe-while-off (new) | TestTheStartGuardRefusesUntilItsProbeAnswers | `start_guard_live_test.go:48: with ENVOY_FANOUT_MARKS off the guard sent its probe $JS.API.STREAM.INFO.KV_envoy_session_marks` |
| mm-vmail-guard-probes-head (new) | TestTheStartGuardRefusesUntilItsProbeAnswers | `start_guard_live_test.go:57: testwait: ... gave up waiting for the guard's probe, refused ...; last read: 0` |
| lane-backfill-skips-block (re-cut for backfill.go) | TestABackfillDecidesALaneSourceOnItsRawHeaderBlock | `laneblock_live_test.go:174: while the read of the writer's wake's block is refused, the backfill's resumption answers 1 writes; want the refusal` |
| tail-read-once (re-cut: a control-added `tailLatched` field set where `core.PresenceTailRead()` is called) | TestEachAbsenceCheckWaitsForThePresenceTheLeaderHeldWhenItBegan | `readers_live_test.go:298: the second absence check owes a retirement of ses_returned_1/... naming revision 1: it weighed absence before the session's newest presence ...` |
| successor-from-durable (re-cut: its reset line is now `r.reset(ctx, cmp.Or(replayFrom, from))`; this version is the one Main keeps) | TestASuccessorResetsBothReadersToTheCheckpointAndTakesBothWrites, scan | `readers_live_test.go:211: testwait: ... gave up waiting for the successor to count the handled write's receipt and hold the presence ...; last read: 0` |
| successor-from-durable | same test, router | `readers_live_test.go:233: testwait: ... gave up waiting for the successor to count the handled write's receipt and hold the presence ...; last read: 0` |
| lane-copy-on-unread-block (re-cut for lane.go's new mark case) | TestAPlantedLaneAnswerIsRefusedOnItsRawHeaderBlock | `laneblock_live_test.go:140: while its block's read is refused, the writer's wake is decided [{Kind:copy ...}]` (and :144) |
| presence-reset-to-tail (re-cut for ReadPresence's openReader call) | TestAFirstStartReadsThePresenceBucketFromItsFirstStoredMessage, store | `readers_live_test.go:160: absence check 2 owes a retirement of ses_first_0/... naming revision 1: the clock counted before the session's newest presence was read` |
| presence-reset-to-tail | TestAFirstStartReadsEveryPresenceAndCountsNoRetainedPosition, scan / router | `readers_live_test.go:175: the owner's state holds no presence of ses_first_0, which the stream's first stored message holds` / `readers_live_test.go:194: ...` |

Every patch under `controls/` passes `git apply --check` but four that were broken before this block and that MmPending
re-cuts in ws-aux: `compare-stored-times`, `mm-vstorage-checkpoint-bound-unraised`, `mm-vstorage-end-key-per-mark`,
`rig-stream-without-lanes`.

## Where to resume (for a fresh worker building the scan side)
Done and passing: the store pieces (handled replay, `FirstWaitingCopy`, `StartGuard`, mark blocks in `lane.go`/`backfill.go`),
the core's reader rule (`protocol.ReadsHeaderBlock`, withholding in `protocol/marks.go`) and the decode on `Scope.Authority`.
Nothing in `internal/fanout/scan` or `internal/fanout/router` is written yet. Remaining, in the block's terms:
1. `scan/marks_loop.go` (or as the block splits it): `MarksLoopConfig` on `scan.Config.Marks` (nil = marks nothing: gate Off,
   no holds, recording PendingSeam); `marksLoop` (`*store.Marks` opened on `cfg.Pinned`, HoldPositions, MarksGate with
   GateAnswer On/Off/Held from the setting, `store.StartGuard`, wake-key and bucket reads; the end retry list; the views
   hand-off under its mutex, drained by the partition at CheckAbsence, Turn, decideNext and Process); `PendingSeam
   {SetPending(sid, pos); EndPending(sid)}` with a default that records calls; `HoldPositions{HoldPosition(sid)}` holding
   nothing by default; `Partition.MarkPending(sid)`; `Partition.BatchBoundReached(sid)` (safe from any goroutine: settle with no
   answer, no EndPending until the put settles); the 32-byte process key drawn once; views loaded from `markcopy.*`
   (`store.Marks.ListOwn` + `ReadFanoutKey`) after core creation in `Acquisition.Activate`, then `core.MarksLoaded`.
2. `scan/marks_apply.go`: at a `WriteMark` (read the session's view before `core.Step`; the core leaves an own put's view as is):
   setting off / guard not answered / owner not in `MarksLoopConfig.OwnerLanes` → `refused: off` before any hold; then
   `native.DecodeMarkSource` (`*ErrBadPublicationID` → `refused: bad_publication_id`, echo with no publication id); SetPending;
   on marksLoop's goroutine: record (`store.Marks.Record`), copy (`ReadFanoutKey markcopy.<sid>`), end key where the record is
   absent/tombstone/ended (`store.Marks.EndKey` → `marks.EndKey/NoEndKey/EndKeyUnknown`), heads (owner read), then
   `marks.ApplyMark` (read authorities only where the decision needs them: decide first with unread heads as `Unanswered`,
   read and decide again on NoAnswer or a write); act per decision (block text "The application"); writes copy first through
   `store.Marks.Write`, Decision 2 resend (`PutRecordAgain`; 10071 → one leader read; full → write back the copy (prior's
   tombstone / `WriteBack(nil)` purge / the record's value) and answer `refused: full`); answers on
   `native.OwnerWakePrefix+owner` with `marks.MarkAnswerID` keyed by wake-key (else the process key), body
   `native.EncodeLaneMessage`, echo key = the mark subject; Applied's `last_below_p` (the partition's own stored copies, tracked in
   `store()`, else `LastBySubject` and the forward walk) and `handled` (`positions.Handled`, 0 where its mailbox identity differs
   from `p.checkpoint.MailboxStreamID`); the answer waits while `HoldPosition(sid)` shows a held source below P; a test seam
   `MarksHooks.MarkStore` (wrap) for the fake-store tests.
3. `scan/marks_owner.go` + `scan/marks_heads.go` (`readStoredContextHead` via `store.LeaderBucket.Value` +
   `listenerwire.DecodeCatchup[CatchupContextHead]`): live = wire-registered; `Decoded` from `Scope.Authority` (no read) or a
   leader part read decoded with `listenerwire.DecodeCatchupAuthorityParts` (kept per session and context id, never per
   revision); `Void`/`Unanswered` as the block says; no live head in the view → leader `STREAM.INFO` of
   `KV_envoy_context_records` (drop the held revision on a new identity, else hold the listing below it) then
   `bus.Client.ListSubjects` of the session's head keys → `NoLiveHeadConfirmed` / `HeadsUnknown`; `HeadsAt` from that read.
4. `scan/marks_absence.go` + the minimal `routed.go` call in `CheckAbsence` (Main merges it with MmPending's pending hold there):
   drain the views; dispatch each write by `Kind`: `WriteRetirement` by `Origin` (absence: registered + revision guard and
   `core.AbsenceRetirementOwed` before a queued resend; end_b / move_back: revision guard only), `WriteReadReleased` →
   `marks.ReleasedBy` on the context's decode → `core.Release`, `WriteMarkWake` → `MarksHooks.MarkWakeDecided`.
5. `partition.go`: the `marks` field; `decide` uses `protocol.ReadsHeaderBlock` (then re-cut `decision-before-step` and
   `lane-rebuild-skips-block`) and dispatches WriteMark; `store()` records each stored copy's mailbox sequence per context;
   `Start`: with a marks config, empty presence position, `store.WithHandled()` to `ReadReaders` (which needs an
   `opts ...PositionsOption` pass-through in store), `core.PresenceMaxAge(p.presence.MaxAge())`; `recoverInPlace`: keep the old
   core until `protocol.New` succeeds, `CarryPresenceFrom`, set the views again, `MarksLoaded`; oldest-waiting reads
   (`store.FirstWaitingCopy` → `core.OldestWaiting`, `core.HandledPosition`) once `HandledComplete` answers true.
6. Every scan/router test the block names (about 35) and their controls (about 50; the block's control list and
   `blocks/rows-mm-apply.md`). Rows that need later blocks (the end rows of `TestTheOwnerCheckReadsEachContextsAuthority` and
   `mm-vrecord-end-waits-decode` → mm-ends; the gate / failed marks-on read rows of `TestRefusedOffComesAheadOfEveryHold` and
   `mm-vmail-off-behind-hold`, `mm-vcopy-off-behind-section6`, `mm-vmail-undeclared-behind-gate`, CR55 → mm-restore) stay out.
7. Final checks: vet `./internal/fanout/...`, gofmt -l, every patch under controls/ applies, the INFRA-8633 scan and router
   tests the partition.go edit reaches by name.

## Departures and readings
1. `HandledComplete`'s gap rule: with only the readers' grants (STREAM.INFO, CONSUMER.INFO, MSG.NEXT, RESET), a message at S-1
   deleted with nothing after it is seen through the durable's own information (nothing pending past the last delivery the
   reader took). A durable on a follower that lags the leader past S-1 could answer early.
2. The same-identity restore row restores the snapshot with its own configuration by hand, since `fanouttest.RestoreBucket`
   refuses a recovery record that names one identity twice.
3. The verified decode rides `protocol.Scope.Authority` rather than separate `ContextRecord.Authority`/`ContextState.Authority`
   fields: Scope already travels from the head adapter (`HeadRecords.scope`, also used by `Resume`) through `ApplyHead` into
   `ContextState`, and `known.Scope` is reused across head revisions, so one field gives "kept from the same context's earlier
   decode" with no other edit. `protocol/eligibility.go` and `store/heads.go` were outside Main's list; both edits are one field.
4. The core still emits a WriteMark for a mark under an own put in flight but leaves the view as it is, so a second mark of a
   session cannot overwrite the first put's pending view (the step answers it nothing).
5. Controls named by me where the block gives none: mm-apply-oldest-takes-marker etc. use the block's names; none invented yet.
