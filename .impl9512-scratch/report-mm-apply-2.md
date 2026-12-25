# Report: block mm-apply, second worker (scan side) — DONE for my share (fourth turn); end-dependent rows left for mm-ends

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512` (on `ec1baa67`). No commit, no jj/git write, no Bazel.
Scratch: `/legion/scratch/tmp/impl9512/mmapply2.Dkwh` (`save.sh`, `mkcontrol.sh`, `prove.sh` as the first worker's
but resolving their own dir; header files `h-*.txt`; logs `leader.log`, `t1.log`, `a1.log`..`a4.log`, `batch1.log`,
`batch2.log`; batch scripts `batch1.sh`, `batch2.sh`).
Test-size rule (Main, mid-run): each new test and each table row at most 25 s measured — every test below is.
Second turn (Main): MmApply3 writes, in new test files, TestATimedOutPutIsSettledOnlyByItsAnswer,
TestAWriteThatLandsAfterTheBatchBoundSetsTheView, TestAnUnavailableMarksStoreStopsNoPartition,
TestEveryArmReadsAMarkSourcesBlock, TestAMarkThroughTheServiceImportApplies, TestARoutedOwnerAppliesAMark and
TestAMarkSourceFromADirectGetIsWithheld with their controls; I stay the only writer of scan/marks_*.go, partition.go,
routed.go, owed.go and export_test.go. PendingWrittenBack is set by a test seam (Main's decision):
`(*Partition).SetMarkView` in `scan/export_test.go`.

## Second-turn changes
- `Partition.MarkView(sid)` (marks_loop.go). The hand-off's `viewChange` lost its unused `refused`/`handled`
  fields and gained `pending *protocol.Position` (a written-back view's SetPending); `serveMarks` now calls part (2)
  in the posted order (SetPending/EndPending).
- `confirmNoLiveHead`'s HeadsAt is the later of the listing's and the leader info's sequence (an empty listing named
  sequence 0, which the ended record's snapshot refuses; found by TestAWrittenBackPendingViewTakesItsStoredEnd).
- Test helper `markAnswered` (marks as the owner does, asking again after 3 s): a mark decided while the session's
  own put is in flight answers nothing, as the spec says, and a takeover's replay of P makes exactly that window.
- **Defect MmApply3 found (Main asked me to settle it): a replayed mark refused off after it applied.** A new owner
  (takeover or rebuild) replays the marks its predecessor's checkpoint did not pass; when such a replay came before
  its start guard's first probe had a result, `stepMark` refused it off at once (`offBeforeState`: guard not
  answered), a second answer `refused: off` to a mark already answered applied. Fix: `store.StartGuard.Probed()`
  (closed at the first probe's answer or refusal, at once with the setting off); `stepMark` refuses for the guard at
  once only once the guard has probed (`marksLoop.awaitsProbe`), and otherwise hands the mark to its job, whose
  `apply` waits for `Probed()` before the gate: with the probe answered the replay is decided from the record
  (Reanswer, the same lane id, so the stream keeps one answer); with it refused the gate answers off as before. The
  job's gate-off branch now answers through `refuseOff` (wake-key for an undeclared owner, as at the step).
  Test row: `TestAMarkAppliedBeforeATakeoverStands` now runs A with `CheckpointEvery: time.Hour` (asserts A's
  checkpoint is below P at the crash), starts B through a proxy withholding the guard's
  `$JS.API.STREAM.INFO.KV_envoy_session_marks`, waits until B's replay of P is pending or answered, releases the probe
  and requires every lane answer to the mark to be applied. Red before the fix:
  `marks_answer_live_test.go:189: after the new owner replayed the mark, it is answered {... Applied:<nil> Refused:0x1e6f158c2870 ...}, want every answer applied`;
  green after: `--- PASS: TestAMarkAppliedBeforeATakeoverStands (6.43s)`. Control `mm-apply-replay-off-before-probe`
  (drops `&& !l.awaitsProbe(off)`): `marks_answer_live_test.go:189: ... Refused:0x187d69c7a4e0 ... want every answer applied`.
  Re-run after the fix, all pass: TestRefusedOffComesAheadOfEveryHold (3 rows, 5.04/4.60/4.71 s),
  TestAnAnswerWithNoWakeKeyUsesTheProcessKey 4.75 s, TestApplyMarkAnswersEachContextsPositions 5.44 s,
  TestTheMarkStepCallsSetPendingAndEndPending 8.67 s, store TestTheStartGuardRefusesUntilItsProbeAnswers 7.03 s.
  The start_guard.go edit moved the first worker's `mm-vmail-guard-probes-head` and `mm-vmail-probe-while-off`;
  both re-cut (headers kept).

## Decisions
- **HandledComplete risk, settled (code change + test).** nats-server v2.15.4 `jsConsumerInfoRequest`
  (server/jetstream_api.go:5596-5741) answers CONSUMER.INFO from the consumer's own leader alone (bar a brand-new
  consumer with no leader yet). That leader is the consumer raft group's, not the stream's, and its NumPending is
  counted on its own server's copy of the stream (`obs.info()` over `mset.store`), which on a follower can lag the
  stream's leader (the same reason `PresenceReader`'s doc gives). So the old check could answer true early. Fix in
  `store/readers.go`: where the replay has not reached `until`, `HandledComplete` reads the stream at its leader by a
  raw STREAM.INFO (`streamLeader`; a grant every reader holds; an answer whose copy names another peer the leader is
  refused) and counts the durable's information only where it came from its consumer leader, that server leads the
  stream and the leader's copy holds `until` (`durableOnStreamLeader`); it also completes where that read's first
  sequence has passed `until`. Otherwise false, read again at the next check. Liveness: false persists only while the
  message at S-1 is gone with nothing written after it to the whole positions bucket and the two leaders differ; with
  history 1 and one keep for every key, an overwrite writes a later message and an age-out ages every earlier one
  first (the first-sequence path), so only a manual purge reaches it.
  `TestTheHandledReplayKeepsTheCheckpoint` now leads the durable from the stream's leader (helper
  `leadDurableFromStreamLeader`) before each of its two "complete" waits, since its gap row is that case.
- `p.marks` is never nil: a nil `Config.Marks` is setting off (every mark refused off, keyed by the process key, no
  mark store read), `protocol.Config.Marks` false, presence/positions read as before.
- Each mark runs as one job goroutine (tracked by `p.runs`), so one session's resends never hold another's mark; the
  core's own-put rule keeps at most one job per session. Every core/part (2) change goes through the hand-off and is
  served on the partition's goroutine (`serveMarks` at `Run`'s loop top, `Turn`, `CheckAbsence`, `decideNext`,
  `Process`).
- An Applied answer waits (`awaitAnswerable`, checked in `serveMarks`) until the partition has settled the mark's
  source (every copy below P stored) and `HoldPosition` shows no source of the session below P; refusals go at once.
- Views at activation are read from `markcopy.*` on the partition's own connection (`ListOwnKeys` + `store.ReadLast`
  on envoy_fanout), so loading reads no mark store whatever the setting; a failed read loads nothing and
  `CheckAbsence` retries (no absence owed until loaded). Written-back pending views from copies are mm-restore's.
- `MarksGate.MarksOn`: Off for setting/guard, Off only where `OpenMarks` answers `bus.ErrNoStream` (buckets missing),
  Held for every other unreadable state (a failed store open, wake-key absent or unreadable).
- `MarksHooks` (in `scan/owed.go`, outside the brief's file list but the block says this struct takes the seams)
  gains `BeforeMarkDecision`, `HoldViews(partition)`, `MarkWakeDecided`, `MarkStore` (wrap). Added
  `Partition.MarksGate()` and `scan/export_test.go` (`ProcessKey`) for tests.

## Files changed
- `scan/marks_loop.go` (new): `HoldPositions`, `PendingSeam`, `RecordingPendingSeam`/`PendingCall`,
  `MarksLoopConfig`, `MarkStore`, `GateAnswer` (`On`/`Off`/`Held`), `MarksGate.MarksOn`, `Partition.MarksGate`,
  process key, `marksLoop` (hand-off, own stored copies + prune, answer waits, decodes, no-head fence),
  `Partition.MarkPending`, `Partition.BatchBoundReached`, `Partition.serveMarks`, `loadViews`/`readViews`,
  `restoreViews`.
- `scan/marks_apply.go` (new): `stepMark`, job `run`/`apply`, `readMark` (current: record / copy tombstone / a
  create's copy's prior), `decide` (end key where record absent/tombstone/ended, heads with no-head listing first,
  parts re-read on a write or NoAnswer), `act` per decision, `put` (Decision 2 resend rule, backoff 1 s→1 min, only
  read after a 10071), `writeMark`, `writeBack`, `writeEnd`, `writePendingEnd`, `reanswer`, `answerApplied`,
  `lastBelow`, lane publish with `MarkAnswerID`/`EndAnswerID`.
- `scan/marks_owner.go` (new): `candidates`, `readHeads`, `confirmNoLiveHead`, `authority`.
- `scan/marks_heads.go` (new): `readStoredContextHead`.
- `scan/marks_absence.go` (new): `dispatchAbsence` (by kind, origin guard, `AbsenceRetirementOwed` before a queued
  absence resend), `readReleased`, `readAges` (handled positions each check; oldest waiting reads once per
  activation/recovery after `HandledComplete`).
- `scan/partition.go`: `marks` field; `newMarksLoop` in contend; core `Marks`/`RewakeInterval` (both `New` calls);
  `loadViews` after core creation in `Activate`; `Start` (empty presence position + `WithHandled` with a marks
  config, `PresenceMaxAge`, guard start); `recoverInPlace` (old core kept until `New` succeeds,
  `CarryPresenceFrom`, `restoreViews`, `PresenceMaxAge`); `serveMarks` in `Process`/`Run`/`decideNext`; `decide`
  uses `ReadsHeaderBlock`, reads the view before the step and dispatches `WriteMark`; `store` notes each copy's
  mailbox sequence (marks config only); `commitProgress` prunes them.
- `scan/routed.go`: `Turn` serves the hand-off; `CheckAbsence` = serve, `loadViews`, presence check, `readAges`,
  `dispatchAbsence` (Main merges with MmPending's pending hold there).
- `scan/owed.go` (`MarksHooks` fields), `scan/scan.go` (`Config.Marks`), `scan/export_test.go` (new).
- `store/readers.go`: `ReadReaders(..., opts ...PositionsOption)`; HandledComplete leader rule.
- Tests: `store/readers_handled_leader_live_test.go` (new), `store/readers_handled_live_test.go` (2 lines),
  `scan/marks_rig_live_test.go` (new helpers), `scan/marks_apply_live_test.go`, `scan/marks_step_live_test.go`.
- Controls (new): listed below.

## Checks run
- `go -C packages/envoy vet -tags natslive ./internal/fanout/...`: no output (last run before the controls batch;
  re-run after the batch finishes). `gofmt -l internal/fanout/`: no output.

## Tests (pod, `-tags natslive -parallel 1 -count=1`, by name; red through its control unless said)
| Test | Pass line / time |
| --- | --- |
| TestTheHandledReplayTrustsOnlyADurableTheStreamLeaderLeads (store) | PASS 6.61s |
| TestTheHandledReplayKeepsTheCheckpoint (store, adapted) | PASS 6.24s |
| TestApplyMarkAnswersEachContextsPositions | PASS 9.18s |
| TestAMarkStopsNoDelivery | PASS 5.95s |
| TestAMarkedSessionsCopiesKeepTheir72Hours | PASS 5.70s |
| TestMarkedAtIsTheSourceTimestamp | PASS 6.39s |
| TestTheMarkStepCallsSetPendingAndEndPending | PASS 8.83s |
| TestAnAnswerWithNoWakeKeyUsesTheProcessKey | PASS 5.16s |
| TestRefusedOffComesAheadOfEveryHold (3 rows) | PASS 5.97s / 4.81s / 5.16s per row |
| TestAMalformedPublicationIDIsRefused | PASS 8.23s |
| TestTheAnswerWaitsForTheHeldWritesBelowTheMark (+CR38 row) | PASS 6.69s |
| TestTheAnswerNamesTheLastCopyAfterATakeover | PASS 8.56s |
| TestTheAnswerNeverRunsAheadOfTheHandledPosition | PASS 5.09s |
| TestAMarkAppliedBeforeATakeoverStands | PASS 8.29s |
| TestARefusedRecordWriteAnswersFull | PASS 6.71s |
| TestARefusedCreateOverATombstoneRestoresIt | PASS 4.28s |
| TestAReplayedRefusedMarkIsAnsweredEndedWhileItsEndStands | PASS 4.33s |
| TestAWrittenBackPendingViewTakesItsStoredEnd (2 rows) | PASS 4.78s / 5.22s (after the writePendingEnd change) |
| TestATakeoverLoadsTheViewsBeforeAnyTickCounts (2 rows) | PASS 8.39s / 8.44s |

## Controls (each: git apply --check, apply, named test failed, git apply -R; see batch1.log)
| Control | Test | Failing line |
| --- | --- | --- |
| mm-apply-handled-follower-info (new, mine) | TestTheHandledReplayTrustsOnlyADurableTheStreamLeaderLeads | `readers_handled_leader_live_test.go:70: with the durable led from n2, a follower of KV_envoy_session_positions's leader n1, HandledComplete answered true; want false until a stream leader's copy counts it` |
| mm-vmail-answer-before-handled | TestApplyMarkAnswersEachContextsPositions | `marks_apply_live_test.go:40: the mark at 14 is answered ... LastBelowP:6 ... LastBelowP:7 ..., want ... LastBelowP:10 ... LastBelowP:11` |
| mm-vmail-stop-delivery | TestAMarkStopsNoDelivery | `marks_step_live_test.go:36: testwait: ... gave up waiting for the copies in ses_delivery_0/...'s mailbox to number 2 ...; last read: []` |
| mm-vmail-ttl-other | TestAMarkedSessionsCopiesKeepTheir72Hours | `marks_step_live_test.go:71: copy 0 of the marked session carries Nats-TTL "96h0m0s", want "72h"` |
| mm-vrecord-clock | TestMarkedAtIsTheSourceTimestamp | `marks_step_live_test.go:93: at the application: the record of N 1 is marked at ...289271495 ... want its source's stored time ...259152786 at 6` |
| mm-vrecord-rewrite | TestMarkedAtIsTheSourceTimestamp | `marks_step_live_test.go:99: after the retry's answer: the record of N 1 is marked at ... from 11, want its source's stored time ... at 6` |
| mm-vmail-end-pending-at-bound | TestTheMarkStepCallsSetPendingAndEndPending | `marks_step_live_test.go:141: after the batch bound, before the put settled, the seam took [... {End:true} ...]` |
| mm-vcopy-wake-key-for-answer | TestAnAnswerWithNoWakeKeyUsesTheProcessKey | `marks_step_live_test.go:181: envoy_fanout holds a wake-key after the answer, want none created` |
| mm-vmail-apply-while-off | TestRefusedOffComesAheadOfEveryHold/the_setting_off | `marks_step_live_test.go:220: testwait: ... gave up waiting for fan-out's answer to the mark ... of ses_off_0 ...` (applied, the answer then waits behind the row's session hold) |
| mm-vmail-apply-while-guarded | TestRefusedOffComesAheadOfEveryHold/the_guard_refused | `marks_step_live_test.go:220: testwait: ... gave up waiting for fan-out's answer to the mark ... of ses_off_0 ...` |
| mm-vmail-undeclared-owner | TestRefusedOffComesAheadOfEveryHold/an_undeclared_owner | `marks_step_live_test.go:220: testwait: ... gave up waiting for fan-out's answer to the mark ... of ses_off_0 ...` |
| mm-vowner-bad-publication-silent | TestAMalformedPublicationIDIsRefused | `marks_step_live_test.go:243: testwait: ... gave up waiting for the answer to the mark with publication id aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ...` |
| mm-vowner-bad-publication-writes | TestAMalformedPublicationIDIsRefused | `marks_step_live_test.go:252: the mark with publication id "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" is answered {... Applied:0x... }, want refused: bad_publication_id with no publication id` (and :256 record, :259 copy) |
| mm-vmail-position-ahead | TestTheAnswerNeverRunsAheadOfTheHandledPosition | `marks_answer_live_test.go:132: the answer names handled 10 for 775e7b40..., ahead of the position 8 its library wrote` |
| mm-vmail-lose-at-takeover | TestAMarkAppliedBeforeATakeoverStands | `marks_answer_live_test.go:160: after the takeover the new owner holds <nil> for the session, want its standing record of N 1` |
| mm-vmail-stop-at-refusal | TestARefusedRecordWriteAnswersFull | `marks_answer_live_test.go:229: testwait: ... gave up waiting for the copies in ses_full_other_0/...'s mailbox to number 1 ...; last read: []` |
| mm-vmail-retry-refused-mark | TestARefusedRecordWriteAnswersFull | `marks_answer_live_test.go:233: once room came back the refused mark's record {... N:1 ...} stands, want none` |
| mm-vmail-keep-refused-copy | TestARefusedRecordWriteAnswersFull | `marks_answer_live_test.go:223: after the refusal the session's copy holds {Record:0x...}, want it written back to none` |
| mm-apply-writeback-higher-version (new; the block's unnamed control) | TestARefusedCreateOverATombstoneRestoresIt | `marks_answer_live_test.go:261: after the refusal the copy holds {Tombstone:0x...} (found true), want the older tombstone {... Version:4 ...}` |
| mm-apply-writeback-drops-prior (new; the block's unnamed control) | TestARefusedCreateOverATombstoneRestoresIt | `marks_answer_live_test.go:261: after the refusal the copy holds {...} (found false), want the older tombstone ...` |
| mm-vmail-views-after-tick | TestATakeoverLoadsTheViewsBeforeAnyTickCounts | `marks_views_live_test.go:75: before its views loaded the new owner requested 1 retirements of the marked context, want none` (both rows) |
| mm-apply-pending-end-no-write (new; re-cut after the writePendingEnd change) | TestAWrittenBackPendingViewTakesItsStoredEnd | `marks_pending_live_test.go:67: the record is {...} (found false), want the written-back mark ended by the ...` and `:70: the copy is {...} (found false), want the ended record's copy` (both rows) |
| mm-vmail-answer-while-held | TestTheAnswerWaitsForTheHeldWritesBelowTheMark | `marks_answer_live_test.go:63: while the hold holds a source below P: fan-out answered the mark ... of ses_held_0 with {...}` |
| mm-vcopy-cr38-mark-waits-hold | TestTheAnswerWaitsForTheHeldWritesBelowTheMark | `marks_answer_live_test.go:60: testwait: ... gave up waiting for the record of ses_held_0 at N 1 ...` |
| mm-vmail-zero-after-takeover | TestTheAnswerNamesTheLastCopyAfterATakeover | `marks_answer_live_test.go:92: while the mailbox read fails: fan-out answered the mark ... of ses_takeover_answer_0 with {...}` (the test now waits for A's checkpoint past its copies before the crash, so B tracks none of them as its own) |

Each control above was then checked again with `git apply --check` (all apply, none left applied), and
`go -C packages/envoy vet -tags natslive ./internal/fanout/...` and `gofmt -l packages/envoy/internal/fanout/` printed
nothing after the batch. Note: in the three off-row controls and the two waits that time out, the other parallel rows
of the same run fail too only because the first wait used up the test binary's deadline.

## Where to resume (in order)
1. (Done) Batch-1, batch-2 and batch-3 controls proven and reversed (tables above).
2. (Done) `MarkView` and the seven drafted tests with their controls; plus TestAWrittenBackPendingViewTakesItsStoredEnd
   (test seam `SetMarkView`) and TestATakeoverLoadsTheViewsBeforeAnyTickCounts with theirs. MmApply3's request
   (writePendingEnd: a lost settlement applies the owner's stored end over the record the read shows, `endOverLanded`)
   is in.
3. Written this turn, both pass, and their controls now proven (Main: a control patch may touch marks/mark.go):
   `mm-vcopy-cr35-fence-across-restore` (a new identity keeps the old identity's fence, marks_owner.go):
   `marks_heads_live_test.go:116: after the restore under a new identity: fan-out did not answer the mark ... of ses_no_head_0 within 10s`;
   `mm-vmail-retake-no-heads` (a retake skips `ownerCheck`, marks/mark.go):
   `marks_retake_live_test.go:64: the retake over a context of another owner is answered {... Applied:0x1ea40f1a8880 ...}, want refused: not_owne[r]`.
   - `TestANoHeadRefusalNeedsTheLeadersListing` (`scan/marks_heads_live_test.go`): row 1 no head anywhere (listing
     refused by the proxy: no answer; then refused not_owner), row 2 a head the view lacks (kept out with
     `cfg.Omit` on `notifications.envoy.context.<sid>.`; listing answered leaderless (`RewriteAnswers` dropping
     `cluster.leader`), then no responder (`StaleAnswers` with a `NATS/1.0 503` header), then the leader: no answer
     each, each listing checked as sent; then `Follow` puts the head in the view and the retry applies), row 3 CR35
     (`RestoreBucket` of envoy_context_records from the earlier snapshot under a new identity: refused not_owner
     within 10 s). `--- PASS: TestANoHeadRefusalNeedsTheLeadersListing (17.17s)`.
   - `TestARetakeAfterAMoveBackReadsTheHeads` (`scan/marks_retake_live_test.go`: an ended (m) record retaken over the
     owner's own context applies with the end kept in prior_ends; over a context naming another owner refused
     not_owner with the record unchanged). `--- PASS: TestARetakeAfterAMoveBackReadsTheHeads (12.20s)`.
   - Third turn: `TestTheOwnerCheckReadsEachContextsAuthority` (`scan/marks_owner_live_test.go`, non-end rows, each
     a subtest with its own world): two bindings both naming the owner: applied; one context of another owner: refused
     not_owner, no record/copy; one naming no owner (`ProjectScopeNone`, owner ""): refused, no record/copy; a decode
     from an earlier revision (registration applied, then `BlockAuthorityPart`, then `Follow`): applied within 8 s with
     the decode's projects, no part read possible; `UndecodedAuthorityHead` Unanswered: no answer for 12 s (past the
     read's own wait), no record/copy, then release and the retry applied with the read's projects; Undecodable and
     FencedAbsent: refused not_owner within 10 s, no record/copy; a higher N over a planted standing record beside an
     Undecodable head: applied, the record's visibility unknown; FencedAbsent with the leader's STREAM.INFO of the part
     answered stale (an answer taken before the head): no answer, no record/copy, the stale answer checked as used.
     First run: all rows pass (6.01/5.76/4.76/5.36/11.11/4.94/5.00/5.45/7.90 s). Controls (all proven, batch4.log):
     `mm-vrecord-answers-unanswered` (Unanswered refused at once):
     `marks_owner_live_test.go:140: while the part read does not answer: fan-out answered the mark ...`;
     `mm-vrecord-void-not-refused` (Void answers nothing): `:158: beside a void head: fan-out did not answer ... within 10s` (both void rows);
     `mm-vowner-create-other-owner`: `:102: the mark is answered {... Applied:0x1d07e14d9840 ...}, want refused: not_owner`;
     `mm-vowner-no-owner-matches`: `:113: the mark is answered {... Applied:0x2686c7183280 ...}, want refused: not_owner`;
     `mm-vrecord-raise-not-unknown` (a raise takes the owner check): `:173: the higher N is answered {... Refused:0x762f4dd21c0 ...}, want applied`;
     `mm-vrecord-decode-by-revision` (store/heads.go keeps a decode only at its revision) and
     `mm-vrecord-apply-without-decode` (Unanswered passes the owner check): see the re-run below; the first batch showed
     the earlier-decode row racing (blocked before the view applied the registration; fixed by `awaitMarker` before
     the block) and the unanswered row hiding the control (released before the read gave up; fixed by waiting 12 s).
   Not written (third turn, Main's list): TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry,
   TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext, TestAnInPlaceRecoveryKeepsTheMarkedSessions, with
   their controls (mm-apply-absence-retry-unchecked, mm-apply-endb-retry-checked, mm-apply-skips-release-read,
   mm-apply-releases-without-end, mm-apply-presence-lost-on-recovery, mm-apply-presence-tail-not-rearmed,
   mm-vmail-view-lost-on-recovery). Also not written: mm-vowner-refuse-own-view, mm-vowner-refuse-leaderless,
   mm-vowner-answer-unread (rows → TestANoHeadRefusalNeedsTheLeadersListing). MmApply3 owns
   TestATakeoverAnswersAMarkFromPositionsWrittenBeforeItsCheckpoint, TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint
   and TestATakeoverReadsRetainedPresenceBeforeDecidingALapse.
   Findings for the next worker: (a) `readReleased` (marks_absence.go) answers a release read from the heads view's
   decode alone and reads no authority; the absence-check test wants a leader read ("is read at the leader", "a failed
   authority read ... stay held", "a late asynchronous read cannot restore that old permission"): read it off the
   partition's goroutine with `marksLoop.authority(ctx, c, parts, true)` and hand `Release` back through the views
   hand-off; the core's `Release` already ignores a read whose `releaseRead` a new view dropped (`setView`).
   (b) For the refused-retry test's "the session marked again so the retained (b) entry goes": no mark from a standing
   record drops a prior end (`markRecord` copies `PriorEnds`); the means I found is the operator rewriting the record
   without the entry before the owner's raise (the raise then copies the rewritten record), unless the plan names
   another. (c) The in-place recovery path is driven by hand in `predecessor_live_test.go`
   (`proxy.Cut`, `RestoreMailbox`, `RecoverAfterHold`, `RebuildStep` loop); the marks test also needs a fake clock and
   absence ticks.
   Final state of the owner-check controls (third turn): `mm-vrecord-apply-without-decode` proven after the unanswered
   row's wait went to 12 s (`marks_owner_live_test.go:141: while the part read does not answer, past the read's own
   wait: fan-out answered the mark ...`). Fourth turn: the earlier-decode row's race is FIXED: the row sets
   `cfg.OnDecided` and waits until the core has decided the registration head's source (its landed sequence from
   `Register`) before `BlockAuthorityPart`; three runs pass (5.23/5.12/4.84 s), and `mm-vrecord-decode-by-revision`
   now fails it alone: `marks_owner_live_test.go:144: while every part read is blocked: fan-out did not answer the
   mark ... within 8s`. Every other row passed in the last full run (5.16/4.60/7.12/5.00/4.55/17.70/6.62/8.78 s).
   Final checks then: `go vet -tags natslive ./internal/fanout/...` and
   `gofmt -l packages/envoy/internal/fanout/` print nothing; every control applies except MmPending's four
   (compare-stored-times, mm-vstorage-checkpoint-bound-unraised, mm-vstorage-end-key-per-mark, rig-stream-without-lanes).
   The replay-refused-off defect is settled (see "Second-turn changes"); its control `mm-apply-replay-off-before-probe`
   is proven, and the re-cuts `mm-vmail-guard-probes-head` (`start_guard_live_test.go:57: testwait: ... gave up waiting
   for the guard's probe, refused ...`) and `mm-vmail-probe-while-off` (`start_guard_live_test.go:48: with
   ENVOY_FANOUT_MARKS off the guard sent its probe $JS.API.STREAM.INFO.KV_envoy_session_marks`) are proven.
   Last `git apply --check` over controls/ (before the guard re-cuts, which now apply): fails only for
   compare-stored-times, mm-vstorage-checkpoint-bound-unraised, mm-vstorage-end-key-per-mark,
   rig-stream-without-lanes (MmPending's four). Last `go vet -tags natslive ./internal/fanout/...` and
   `gofmt -l internal/fanout/`: no output.
4. (Done) Re-cut the controls my edits moved, each proven by its header's command (`reach.log`):
   - decision-before-step: scan `scan_live_test.go:712: the hook took the source at 7 as ...`; router
     `router_live_test.go:220: the hook took the source at 12 as ...`
   - lane-rebuild-skips-block: `laneblock_live_test.go:254: while the read of w2's block is refused, the rebuild ends after 0 reads of it, <nil>; want it held at w2, ...`
   - resume-above-checkpoint: `restore_live_test.go:1608: resume above checkpoint 5 at source 6: scan: partition 1 was handed source 6, at or below the last it has, 11`
   - retirement-not-kept (hunk now in marks_absence.go): `absence_live_test.go:119: testwait: ... gave up waiting for the kept retirement request to be stored once the stream accepts again ...`
   - scan-holds-replaced-delivery: `restore_live_test.go:1532: testwait: ... gave up waiting for the recreated durable's acknowledgement floor to reach 6 ...`
   - source-check-unwired: scan `scan_live_test.go:1428: ... holds copies of the sources [8 9], want [9]`; router `router_live_test.go:747: ... [8 9], want [9]`
   `git apply --check` over controls/ now fails only for MmPending's four and `merge-state-unrouted` (router/route.go,
   changed by MmApply3's router edit; told MmApply3).
5. (Done) INFRA-8633's reached tests by name, all pass: scan (TestAnOwnerHandsTheDecisionHookEachSourceItsCoreDecides,
   TestAnOwnerRequestsTheRetirementOfAContextAbsentPastTheLimit, TestAnOwnerWithTheSourceCheckOnWithholdsAForgedSource,
   TestAFirstStartReadsEveryPresenceAndCountsNoRetainedPosition, TestASuccessorResetsBothReadersToTheCheckpointAndTakesBothWrites)
   `ok .../fanout/scan 41.961s`; router (TestARoutedOwnerHandsTheDecisionHookEachSourceItsCoreDecides,
   TestARoutedOwnerWithTheSourceCheckOnWithholdsAForgedSource, TestAFirstStartReadsEveryPresenceAndCountsNoRetainedPosition,
   TestASuccessorResetsBothReadersToTheCheckpointAndTakesBothWrites) `ok .../fanout/router 27.065s`; store
   (TestARebuildAfterAMailboxRestoreDecidesALaneSourceOnItsRawHeaderBlock, TestABackfillDecidesALaneSourceOnItsRawHeaderBlock,
   TestAScanOwnerDropsThePulledDeliveriesOfAReplacedNotificationsStream, TestAForcedRestartRecopiesEveryEligibleSourceAboveTheCheckpoint)
   `ok .../fanout/store 20.548s`.

## Departures and open points
1. HandledComplete now needs the durable's consumer leader on the stream leader's server for the gap case (above).
2. Not built here (later blocks or decisions): the end retry list (an end write refused for room only logs and
   answers nothing), the reconcile/gate rows (mm-restore), `PendingWrittenBack` views from a write-back.
3. `MarksHooks` fields were added in `scan/owed.go`, `Partition.MarksGate()` and `scan/export_test.go` exist for
   tests.
4. Control edits for two controls were made with `sed` (follower-info) before I switched to the edit tool; the patch
   files are correct either way.

## Fourth turn (Main: do (1) and the end-free rows of (2), then finish)
- (1) Done: the owner-check row "a decode from an earlier revision" waits, through `cfg.OnDecided`, until the core
  has decided the registration head's source before blocking the part reads; 3 runs pass (5.23/5.12/4.84 s);
  `mm-vrecord-decode-by-revision` fails it alone (`marks_owner_live_test.go:144: ... did not answer ... within 8s`).
- (2) The readReleased defect, fixed: `Partition.readReleased` (marks_absence.go) no longer weighs the heads view's
  decode on the partition's goroutine. It reads the context's authority parts at envoy_context_records' leader off
  the goroutine (`marksLoop.leaderAuthority`, split out of `authority` in marks_owner.go; Decoded is cached as
  before) and posts a `releaseRead{record, auth}` on the views hand-off (`viewChange.released`); `serveMarks`
  calls `grantRelease`, which grants `core.Release` only while the session's view still stands on the record the
  read was made under (same version and N) and `marks.ReleasedBy` answers released, so a read answering after a new
  view grants nothing. A read that fails (Unanswered) or a Void read releases nothing.
  Test, written first: `TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext` (`scan/marks_absence_live_test.go`,
  fake owner clock, check each 100 ms of it, record planted standing before activation, contexts registered and waited
  on through `OnDecided`). Rows: (i) standing binding 2 with a retained end (b) of binding 1 applied 48 h after the
  start: binding 1's authority is read at the leader (part reads recorded at the proxy), no request before the bound
  counted from the end's application, then one request naming the context's head revision; binding 2's context held;
  (ii) binding 1 with a matching end (b) but every part read blocked (`BlockAuthorityPart`): no request past three
  bounds (the owner's clock keeps moving while each blocked read gives up, since a wall-clock sleep let the liveness
  key lapse); (iii) standing binding 3, retained end (b) of binding 2 only, contexts of bindings 3, 0 and 1: none
  requested past three bounds.
  Red before the fix: row (i) `marks_absence_live_test.go:165: testwait: ... gave up waiting for the absence check's
  read of the released context's authority at the leader` (rows ii and iii then failed only by the used-up deadline,
  so their red under the old code was not seen on its own). Green after the fix: (i) 6.55 s, (iii) 7.72 s; (ii) see
  the last run: (i) 13.09 s, (ii) 20.48 s, (iii) 11.80 s, `ok ... 45.467s`.
  Controls (beyond the Verification's), both proven: `mm-apply-skips-release-read` (WriteReadReleased dropped) on row
  (i): `marks_absence_live_test.go:165: testwait: ... gave up waiting for the absence check's read of the released
  context's authority at the leader`; `mm-apply-releases-without-end` (a lower binding released with no matching end
  (b)) on row (iii): `marks_absence_live_test.go:209: the owner requested map[25ab04b4...:[8] e4edc876...:[12]] past
  three bounds, want the standing binding's, generation 0's and the lower binding's contexts held`.
- Rows that need an owner's end applied, left for mm-ends' worker once the end reader exists (no end reader or end
  application exists in scan now):
  1. `TestTheOwnerCheckReadsEachContextsAuthority`: "the owner's end (a) of a standing mark that holds such a head:
     applied and answered ended while the head stays undecoded" and "the owner's end (b) of a standing mark that holds
     such a head and one registered context of its binding: applied and answered while the head stays undecoded, the
     registered context's retirement requested and the loss-mark context left as it was, with no part read of it",
     with control `mm-vrecord-end-waits-decode` (an end (a) or (b) that ends the record held until a head decodes),
     then `TestMarksVRecord2`.
  2. `TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry` (whole test): row 1 per the architect (plan v60):
     the retained (b) entry of the first binding goes because the owner's end key comes to name a later end (b) of the
     same owner for a THIRD binding older than the standing mark's binding (the record stays standing, the entry is
     replaced; never an end of the standing binding, never an operator rewrite); row 2 an end (b)'s snapshot request
     refused, the session marked anew, room freed: sent again and the context retires. Controls
     `mm-apply-absence-retry-unchecked`, `mm-apply-endb-retry-checked`. The scan side it checks exists:
     `dispatchAbsence` drops a queued absence request the core no longer owes (`AbsenceRetirementOwed`) and keeps an
     end (b)'s by revision alone.
  3. `TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext`: "a release confirmed before its absence bound
     but whose retained (b) is then removed by a new end is cancelled and stays held, and a late asynchronous read
     cannot restore that old permission" (the scan side is in: `grantRelease` checks the record version, and the
     core's `setView` drops `released`/`releaseRead`).

## Fifth turn
- Absence-check row "a later presence restarts the clock" (in `TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext`):
  only a takeover gives an owner whose clock runs with the wall clock a saved absence past the bound, so owner A
  (clock moved ahead, its part reads blocked once it has decided the context's head, so it releases nothing) counts
  the saved absence past 72 h and crashes; owner B (clock starting at the wall clock) reads the context's authority at
  the leader and releases it from an end (b) applied 24 h before the start; a presence the server then stores (B's
  presence reader checked to have taken it) is the later, so no request by 60 h after start (the end's bound passed at
  48 h), then one request naming the head revision. Tried first and dropped: an owner clock started 100 h behind the
  wall clock (no release read ever came on it). The row passes at 10.99 s. The core already gave this behaviour, so it
  was green when written; its control (the block names none for this row; the name is mine, beyond the
  Verification's) is `mm-apply-release-ignores-presence`: a released context's clock is not reset by a presence and
  its absence counts from the end alone (two hunks in protocol/absence.go). Result in batch5.log (below).
- `TestANoHeadRefusalNeedsTheLeadersListing` (22.2 s in MmApply4's run) is split into three top-level tests, each its
  own world, the no-answer windows 2 s: `TestANoHeadRefusalNeedsTheLeadersListing` (no head anywhere),
  `TestANoHeadRefusalWaitsForAHeadTheViewLacks` (leaderless, no responder, the leader's listing; applied once the view
  holds the head), `TestANoHeadListingDropsItsFenceAtANewIdentity` (CR35: a refused mark under the old identity sets the
  fence, then the restore). Headers re-pointed: `mm-vowner-refuse-leaderless` and `mm-vowner-answer-unread` →
  TestANoHeadRefusalWaitsForAHeadTheViewLacks; `mm-vcopy-cr35-fence-across-restore` →
  TestANoHeadListingDropsItsFenceAtANewIdentity; `mm-vowner-refuse-own-view` stays on TestANoHeadRefusalNeedsTheLeadersListing.
- batch5.log: the split tests pass (6.62 / 10.62 / 4.64 s, `ok ... 21.894s`); each control fails its re-pointed test:
  `mm-vowner-refuse-own-view`: `marks_heads_live_test.go:81: while the leader's listing of the session's head keys does
  not answer: fan-out answered the mark ...`; `mm-vowner-refuse-leaderless`: `:110: while a member that knows no leader
  answers the listing of a head the view lacks: fan-out answered the mark ...`; `mm-vowner-answer-unread`: `:117: while
  the listing of a head the view lacks reaches no responder: fan-out answered the mark ...`;
  `mm-vcopy-cr35-fence-across-restore`: `:148: after the restore under a new identity: fan-out did not answer the mark
  ... within 10s`; `mm-apply-release-ignores-presence`: `marks_absence_live_test.go:245: before the bound has passed
  since the session's later presence the owner requested map[41f6635b...:[4]], want none`.
- Final checks (fifth turn, after every edit): `go -C packages/envoy vet -tags natslive ./internal/fanout/...` and
  `gofmt -l packages/envoy/internal/fanout/` print nothing; `git apply --check` passes for every patch under
  controls/ except MmPending's four; none of my controls is left applied. Full
  `TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext`: all four rows pass (6.52 / 18.09 / 7.37 / 7.81 s,
  `ok ... 39.812s`). MmApply4 asked me for no scan change.
- Final checks (fourth turn, after every edit): `go -C packages/envoy vet -tags natslive ./internal/fanout/...` and
  `gofmt -l packages/envoy/internal/fanout/` print nothing; `git apply --check` passes for every patch under
  controls/ except MmPending's four (compare-stored-times, mm-vstorage-checkpoint-bound-unraised,
  mm-vstorage-end-key-per-mark, rig-stream-without-lanes); none of my controls is left applied.
  `TestTheOwnerCheckReadsEachContextsAuthority` re-run after the `leaderAuthority` split: every row passes
  (6.27/5.50/8.31/6.88/4.55/5.05/16.60/4.57/4.53 s, `ok ... 62.312s`).
- Handed to MmApply4 by Main: TestAnInPlaceRecoveryKeepsTheMarkedSessions and the controls mm-vowner-refuse-own-view,
  mm-vowner-refuse-leaderless, mm-vowner-answer-unread. MmApply3: the three handled/presence takeover tests.
