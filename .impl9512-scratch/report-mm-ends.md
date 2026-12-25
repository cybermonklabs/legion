# Report: block mm-ends (INFRA-9512) — PARTIAL (second worker: see "Second worker" at the end and its "still to do")

## Second turn (Main: the two code gaps first, then the list)
- Gap (b), per-session order: `tryDue` now hands each session's first due entry to a goroutine of its own (`busy`
  sessions skip), so an end whose put never settles holds only its own session's later ends; `endOutcome`
  (done / retry / wait) replaces the bool; `schedule`/`withhold` and `removalsDue` take the ends mutex. Test written
  first: `TestAnUnsettledEndHoldsNoOtherSessionsEnd` (`marks_ends_order_live_test.go`, a MarkStore wrapper whose
  puts of one session never settle). Red on the serial code: `marks_ends_order_live_test.go:72: testwait: ... gave up
  waiting for fan-out's answer to the end key end.theorem-session.ses_end_free_0`. Green: `--- PASS (8.22s)`.
- Gap (a), an entry goes with its end key: `dropGoneEntries` (marks_removals.go) drops from each record about to be
  written every (a)/(b) entry whose end key (owner's or .op) no longer reads present naming it, and every (c)/(m)
  entry EndedStreamAge after it applied; called in my `applyEnd` and in marks_apply.go's `writeMark`, `writeEnd`,
  `writePendingEnd` (one line each). `endKeyNames` replaces `endKeyStands`. Test written first:
  `TestAnEntryGoesWithItsEndKey`. Red on the old code: `marks_ends_order_live_test.go:110: the mark of N 3 written
  after the end key's delete is {... PriorEnds:[{... Case:a N:1 ...}] ...}, want the end (a)'s entry gone`. Green:
  `--- PASS (11.89s)`.
- End (c) at an activation applied nothing before: an end with no position of its own (end (c)) wrote `Ended.Applied`
  with no stream identity, which the codec refused ("stream_id is not a stream identity"). Fixed in `applyEnd`: such
  an end applies at envoy_context_records' identity and last sequence, where its heads were read.
- End (c) tests (`marks_endc_live_test.go`), each run alone: TestAnEndCWhenTheSessionRetiresItsContexts PASS
  (own retirement 5.95s, requested retirement 8.18s); TestNoEndCFromACollectedOrUndecodableHead PASS 12.73s;
  TestEndCIsDerivedAgainAtStartAndTakeover PASS 7.37s after the test fix below.
- Binding-0 row, root cause (copy-only diagnostics, removed): no code defect. The test stopped owner A before its
  checkpoint passed the last mark (retired0's), so owner B replayed that mark at its activation; the replay's job,
  finding no live head (the binding-0 context had retired), decided `marks.EndMThenRefuse` (the mark core's rule) and
  wrote the record ended (m) (`Ended` set, version 2, B's term); B's activation end (c) check had found the view pending
  on that replay and left it to the write's settle (as the block says), and the settle left it ended. The row expected
  (c) of a scenario the block states without a replay. Fix (test only): `stopPastMarks` stops A once its checkpoint has
  passed every source then held, in this test and in TestNoEndCFromACollectedOrUndecodableHead.
- Controls cut into `controls/` (each applies to the shared tree and the copy): `mm-ends-serial-retry-list`,
  `mm-ends-entry-kept-after-key`, `mm-vmail-c-only-on-arrival`, `mm-vlongstop-collected-as-retired`,
  `mm-ends-unreadable-head-retired`, `mm-vcopy-end-against-no-record`, `mm-vmail-drop-refused-end`,
  `mm-vmail-end-b-no-request`. Proven (applied in the copy, its test failed, reversed):
  `mm-ends-serial-retry-list` → `marks_ends_order_live_test.go:72: testwait: TestAnUnsettledEndHoldsNoOtherSessionsEnd:
  gave up waiting for fan-out's answer to the end key end.theorem-session.ses_end_free_0` (30.41 s);
  `mm-ends-entry-kept-after-key` → `marks_ends_order_live_test.go:110: the mark of N 3 written after the end key's
  delete is {... PriorEnds:[{... Case:a N:1 ...}] ...}, want the end (a)'s entry gone` (12.14 s);
  `mm-vcopy-end-against-no-record` → `marks_ends_pending_live_test.go:36: while the mark's record put is held: fan-out
  answered the end key end.theorem-session.ses_end_pending_0 with {... Absent:true ...}, want no answer` (5.81 s);
  `mm-vmail-end-b-no-request` → `marks_ends_live_test.go:195: testwait: TestAnEndBDeletesNoCopy: gave up waiting for
  the end (b)'s retirement requests of both contexts` (30.51 s); `mm-vlongstop-collected-as-retired` →
  `marks_endc_live_test.go:226: at the start, its retired heads collected: the record of ses_endc_collected_0 is {...
  Ended:...}` (10.84 s); `mm-ends-unreadable-head-retired` → `marks_endc_live_test.go:227: at the start, a head that
  does not decode beside the retired one: the record of ses_endc_garbled_0 is {...}` and `:231` at the takeover;
  `mm-vmail-drop-refused-end` → `marks_ends_full_live_test.go:34: testwait: TestARefusedEndWriteIsRetriedInTheBackground:
  gave up waiting for fan-out's answer to the end key end.theorem-session.ses_end_refused_0`;
  `mm-vmail-c-only-on-arrival` → `marks_endc_live_test.go:195: testwait: TestEndCIsDerivedAgainAtStartAndTakeover: gave
  up waiting for the record of ses_endc_stopped_0 ended (c)` (40.54 s). This control first PASSED the test: the stop's
  retirement heads were still sources for the new owner, so their arrival ended (c) anyway. The test now has an owner
  with ENVOY_FANOUT_MARKS off decide them and commit past them before the new owner starts (`fanout-off`), so only
  the activation's derivation can end (c); PASS 9.50s.
- `git apply --check` over every patch in `controls/` on the shared tree: 655 patches, none fails (before the last
  three patches).
- Reader tests, each PASS: store TestTheEndReaderReadsAgainAtEachReset (a reset reads every key again 6.23s; a former
  owner's pull resets to 1 5.14s; a lost delivery with no later put 9.96s; the delivery and the first forward reset's
  both lost 12.44s; an unmatched barrier key at the tail 10.38s), store TestTheEndReaderReadsOnlyEndKeys 7.22s, scan
  TestTheEndReaderReadsAgainAtEachReset (CR66: keys put before wake-key reads, kept past EndKeyKeep, neither deleted,
  both answered once wake-key reads) 15.00s. Lost deliveries stand as a second pull on the durable from `BeforePull`
  (a former owner's), CheckEvery 1 s; rows count takes after the reader's post-expiry reset to 1, a named reset point.
  TestTheEndReaderReadsOnlyEndKeys is in `store`, not `scan`: only the store sees what the reader hands the step.
  The CR66 test first failed on the test itself: sessions with no context gave HeadsAt sequence 0, which the ended
  record's snapshot refuses; the sessions now have registered contexts, as every marked session does.
- Controls proven: `mm-ends-one-reset-per-tail` → `end_reader_live_test.go:166: testwait: ... the delivery and the
  first forward reset's both lost: gave up waiting for the lost end key taken after a forward reset` (the other rows
  then fail only for the used-up deadline, the subtests running one at a time); `mm-vcopy-reread-each-check` →
  `end_reader_live_test.go:199: the end key was taken 6 times, 2 before: no received end comes again` and `:175`.
  `mm-vcopy-end-against-no-record` re-cut after applyKeyed's switch (below).
- TestAnOlderEndBBesideATakeLeavesTheRecordStanding (marks_ends_pending_live_test.go): held row 6.51s, not-held row
  5.34s, PASS.
- For MmRestore (its request): applyKeyed takes `MarkPending(sid)` and waits (endWait) on `ReconcileUnsettled` as on an
  own put; applyEndC waits first where `MarkPending(sid)` is `ReconcileUnsettled`; the unused `pendingOf` is gone.
- More controls proven: `mm-vcopy-cr66-no-reset-at-wake-key` (the reader opened whatever the gate, no reset at the
  gate's opening) → `marks_endkeys_live_test.go:239: testwait: TestTheEndReaderReadsAgainAtEachReset: gave up waiting for
  fan-out's answer to the end key end.theorem-session.ses_cr66_own_0`; `mm-vcopy-end-against-no-record` (re-cut) →
  `marks_ends_pending_live_test.go:46: the end (a) is answered {... Absent:true ...}, want ended (a) at N 1`;
  `mm-vmail-older-b-ends-record` (mm-rules' patch of marks/end.go, run against this block's test too) →
  `marks_ends_pending_live_test.go:161: testwait: ... the reader held until the take: gave up waiting for the older end
  (b)'s entry in the standing record`.
- Removal tests (`marks_removals_live_test.go`, keeps 5 s through MarksLoopConfig), each PASS:
  TestTheEndKeyKeepCountsFromTheAnswer 17.94s, TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey 16.57s (its key's
  delete before the record's, tombstone case (a) N 1, the tombstone then purged), TestACOrMRecordGoesAStreamsAgeAfterItsEnd
  13.40s (tombstone case (c) N 1). Controls cut: `mm-vcopy-keep-from-write` → `marks_removals_live_test.go:65: the end
  key is gone 3.003s after its answer, before EndKeyKeep 5s counted from the answer`; `mm-vcopy-never-delete-end-key` →
  `marks_removals_live_test.go:67: testwait: ... gave up waiting for the end key's delete EndKeyKeep after its answer`;
  `mm-vcopy-never-delete` → `marks_removals_live_test.go:84: testwait: TestACOrMRecordGoesAStreamsAgeAfterItsEnd: gave up
  waiting for the tombstone of ses_c_goes_0`; `mm-vcopy-delete-on-apply` → `marks_removals_live_test.go:112: the ended
  record went while its end key at 1 stands`.
- TestATombstoneGoesAfter96Hours PASS 19.33s: a tombstone purged TombstoneKeep after its record's delete; CR6: a purge
  held at BeforeTombstonePurge until a new binding's first mark wrote its live copy, released: refused, the live copy
  and the new record standing. Controls: `mm-vcopy-cr06-purge-no-cas` → `marks_removals_live_test.go:181: after the
  held purge's release the copy is {...} (found false), want the new binding's live copy`; `mm-vcopy-tombstone-kept` →
  `marks_removals_live_test.go:165: testwait: ... gave up waiting for the tombstone's purge TombstoneKeep after the
  delete`. Not written: its deposed-owner row (a held purge released after a takeover).
- `git apply --check` over `controls/` on the shared tree: 673 patches; 2 fail, neither mine: `mm-vmail-count-every-key`
  (scan/marks_stats.go) and `pending-absence-retires` (scan/marks_absence.go), both files MmWakes edits.
- Re-run after the per-session change, copy, all PASS: TestEveryAnswerEchoesItsRequest 10.56s, TestAnEndBDeletesNoCopy
  5.71s, TestAReplayedEndRetiresOnlyItsSnapshot 9.75s, TestAReplayedEndChangesNothing 9.89s,
  TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass 14.76s, TestAnEndKeyAppliesAfterAnyStop 15.38s,
  TestAnOwnerEndKeyAppliesOnlyWhereItsHeadersPass 14.55s; TestAWrittenBackPendingViewTakesAnEndOfItsN 9.98s,
  TestAnEndOfAPendingSessionWaitsForTheWrite 12.83s, TestARefusedEndWriteIsRetriedInTheBackground 10.96s,
  TestAFullMarksBucketStopsNoPartition 16.63s; reached mm-apply tests TestATimedOutPutIsSettledOnlyByItsAnswer 17.30s,
  TestAWrittenBackPendingViewTakesItsStoredEnd (4.65/5.04s), TestAReplayedRefusedMarkIsAnsweredEndedWhileItsEndStands
  10.87s (times are higher than alone: other workers' runs load the pod).
- TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge PASS 19.09s (its basic row: the end key deleted, the
  answered key left, a crash: the restart's first walk purges the answered key and answers nothing again). The
  restore rows are mm-restore's.
- Deferred mm-apply rows: TestTheOwnerCheckReadsEachContextsAuthority's two end rows written (marks_owner_live_test.go):
  the owner's end (a) beside a head with no decode, applied and answered ended while the head stays undecoded
  (16.44s); the owner's end (b) beside such a head and a registered context of its binding, answered, the registered
  context's retirement requested and the loss-mark context not (15.95s). Control `mm-vrecord-end-waits-decode` cut.
- For MmRestore (its request): sweepTombstones, past a tombstone's keep and after BeforeTombstonePurge, writes a
  tombstone that holds pending over with the key that holds that pending alone (version the tombstone's, this
  owner's term) through WriteBack at the revision read (`pendingAlone`); MmRestore writes the row in
  TestATombstoneGoesAfter96Hours and the control `mm-vcopy-cr09-purge-pending-tombstone`.
- `mm-vrecord-end-waits-decode` proven → `marks_owner_live_test.go:231: testwait: TestTheOwnerCheckReadsEachContextsAuthority/
  the_owner's_end_(a)_beside_a_head_with_no_decode: gave up waiting for fan-out's answer to the end key
  end.theorem-session.ses_end_a_unknown_0` (the (b) row then fails for the used-up deadline).
- `mm-vcopy-cr06-purge-no-cas` and `mm-vcopy-tombstone-kept` re-cut after the pending-tombstone change and proven again:
  `marks_removals_live_test.go:183: after the held purge's release the copy is {...} (found false), want the new
  binding's live copy`; `marks_removals_live_test.go:167: testwait: ... gave up waiting for the tombstone's purge
  TombstoneKeep after the delete`.
- Shared tree: `go vet -tags natslive ./internal/fanout/scan/ ./internal/fanout/store/` prints nothing; the named
  `go vet -tags natslive ./internal/fanout/... ./internal/catchup/...` fails only on MmZero's file:
  `internal/fanout/scan/marks_zero_buckets_live_test.go:75:59: undefined: marksobjectNone`. `gofmt -l` on every file I
  changed prints nothing.
- Named controls of the first-turn tests, cut (core patches touch marks/end.go, as mm-rules' do): `mm-vmail-replay-ends-new`
  (a replay of the owner's binding ends the record at any N) → `marks_ends_live_test.go:241: after the replayed end the
  record is {... N:2 ...}` with Ended set (proven); `mm-vmail-scope-by-binding` (no snapshot bound) →
  `marks_ends_live_test.go:284: the replayed end requested map[<early>:[4 4 4] <late>:[12]], want only the early
  context` (proven); `mm-vmail-replay-newer-binding` first PASSED the test (the newer binding's context registered
  after the end, so the snapshot bound alone left it out); the test now registers it before the end (b), inside the
  snapshot (PASS 8.02s), and the control fails it: `marks_ends_live_test.go:285: the replayed end requested
  map[<newer>:[8 8 8] <early>:[4 4 4]], want only the early context`. `mm-vcopy-cr67-echo-record-case` →
  `marks_echo_live_test.go:88: the owner's end (a) of the same N is answered {... Echo:{... Case:b} ...}`;
  `mm-vcopy-cr67-mark-no-key` → `marks_echo_live_test.go:48: testwait: ... gave up waiting for fan-out's answer to a mark
  of ses_echo_both_0 at N 1` (the lane codec refuses an answer with no key, so none is stored).
- Last `git apply --check` over `controls/` on the shared tree: 688 patches; the same 2 fail, neither mine
  (`mm-vmail-count-every-key`, `pending-absence-retires`, MmWakes' files).
- The scratch copy now holds the shared tree's `internal`, `listenerwire` and `topology` as they built at 01:3x
  (MmRestore's row in my tombstone test needs its helpers), so controls are proven against every worker's code.
- Defect MmZero found, fixed: applyKeyed dropped (endDone) an end the reader took under a new identity of
  envoy_session_ends that the marks store adapter had not read yet (the reader's check and the adapter's run on
  separate timers), so after an ends-only restore that end never came again. Now `EndReader.Identity()` (atomic) is
  the identity the reader reads under; a delivery under it but not the adapter's waits (endRetry) for the adapter, and
  only one under neither is dropped. Red: MmZero's row of TestAnEndsOnlyNewIdentityGatesNothing with CheckEvery 1 s
  ("gave up waiting for the end key answered under the new identity"). My own row for it failed for reasons of the
  ends rule's restore setup (mm-restore's), so I removed it. The regression row is not written yet: MmZero stopped at
  its budget and recorded the plan in report-mm-zero.md: a third row of TestAnEndsOnlyNewIdentityGatesNothing, "an end
  the reader takes under the new identity before the adapter reads it is answered once the adapter does" (row 2's ahead
  clock, EndReaderHooks.CheckEvery 1 s, wait ~3 s after both ends-identity records land, then step past the adapter's
  minute). The control `mm-ends-drop-new-identity` (the old `return endDone`; header in the scratch dir) is cut and
  proven against that row once it exists.
- Shared tree now builds: vet of scan and store prints nothing. Smoke run there (pod heavily loaded):
  TestTheEndReaderReadsAgainAtEachReset (scan, CR66) 28.82s — over 25 s, so its keep is now 3 s of its own (was 6 s):
  re-run in the shared tree PASS 18.21s; TestAnUnsettledEndHoldsNoOtherSessionsEnd 20.70s, TestAnEndBDeletesNoCopy
  14.40s.
- Next: the remaining end (c) tests (TestEndCIsCheckedAtEachAcceptedHead, TestALossMarkSessionsOwnRetirementEndsItsMarkByC);
  TestAPendingRetakeStopsTheEndedRecordsDelete and the answered. listing row; missing rows;
  TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry and the absence-check row; the other named controls
  (mm-vmail-end-b-deletes-copy, mm-vmail-ends-as-messages, mm-vowner-op-*, mm-vowner-owner-end-*,
  mm-vmail-takeover-waits, mm-vmail-stop-on-end-refusal); the named tests in the shared tree once it builds.

## First turn

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel, no BUILD edit
(the new Go files need Gazelle). MmWakes edits scan at the same time; while its edits left scan unbuildable in the
shared tree, my tests ran in a scratch copy: `/legion/scratch/tmp/impl9512/mmends.x8Jk/repo` (`GOWORK=off`). In that
copy owed.go, marks_loop.go and partition.go are the base (`jj file show -r @-`) plus my hunks alone
(`mmends.x8Jk/mine-shared.patch`); `mmends.x8Jk/sync-mine.sh` copies my other files in; `mmends.x8Jk/ctl.sh` is the
control helper (save / make / prove in the copy), not yet used.

## Files
- `store/end_reader.go` (new): `EndDelivery`, `EndReaderHooks{BeforePull, CheckEvery}`, `EndPullExpiry`, `EndReader`,
  `(*Owner).ReadEnds(ctx, take, hooks)`, `ReadAgain`, `Stop`. Reader: reset to 1 at open; takes each delivery whose
  consumer sequence follows the last; a skipped or repeated one resets to 1; after an empty pull below the leader's
  tail (read each CheckEvery) a forward reset to the sequence after the last end taken, at most once each CheckEvery;
  a new identity or a tail below the last taken resets to 1; a reset to 1 once EndPullExpiry (1 s, real time) has
  passed since the start. Marks methods: `EndBlock`, `ReadEndKeyAt`, `DeleteEndKeyAt` (identity, subject and stored
  time checked, else `ErrEndKeyMoved`), `ListOwnAnswered(ctx, minSeq)`, `ReadMarksKey`, `RecordStoredAt`, `ReadEndKey`.
- `scan/marks_ends.go` (new): the ends step: `startEnds`, `runEnds`, `endsPass` (gate On → reader opened, initial
  answered walk, `BeforeTakeoverEndC`, `ReadAgain` at each gate opening and after a missed delivery, end (c) check of
  every marked session), the end retry list (`endWork`, backoff 1 s → 1 min, a pending own put waits for its view),
  `takeEnd` (partition filter; not taken while the gate is shut), `applyKeyed` (header rules
  `CheckOwnerEndKey`/`CheckOperatorEndKey` on the block read by sequence, undecodable value, withholding),
  `applyEnd` (`marks.ApplyEnd`, copy-first write under Decision 2's `put`, refused full → retry list, 10071/lost →
  read again, answers by `EndAnswerID`, answered key written once, end (b) requests via `RequestRetirement`, failures
  queued for the next check of absence), end (c) (`applyEndC`, `endCHeads`, `marks.EndCDue`: absent head no head,
  undecodable Unreadable, Void names no owner, Unanswered live / unknown unreadable → unattributed → retry),
  `endsIdentityNamed` (both ends-identity records), heads view through the hand-off (`headsRequest`).
- `scan/marks_removals.go` (new): answered walk (initial before any answer; each re-wake interval; other identity
  purged once both records name the current one; no message at end_seq → purge; past keep → delete by sequence then
  purge; else scheduled), scheduled deletes with a fresh read of the answered tuple and identity, withheld-key
  deletes at stored time + EndKeyKeep, ended-record deletes ((a)/(b) at EndKeyKeep after the write and only once no
  end key still names the end; (c)/(m) at EndedStreamAge; never while the view is not ended; tombstone with the
  record's own case and N, as `marks.deletedAs` chooses it), tombstone purges at the revision read with
  `BeforeTombstonePurge`.
- `scan/marks_loop.go` (my lines only): `MarksLoopConfig.EndKeyKeep/EndedStreamAge/TombstoneKeep/EndReaderHooks`;
  `MarkStore` gains the end-store methods; `viewChange.heads/retire`; `marksLoop.ends`; `serveMarks` answers a heads
  request, queues a retire write and calls `viewSettled` after each set view.
- `scan/owed.go`: `MarksHooks.BeforeAnsweredWalk`, `BeforeTakeoverEndC`, `BeforeTombstonePurge`.
- `scan/partition.go`: `Start` calls `startEnds`; `decide` checks end (c) after each accepted sourced head.
- `scan/marks_put_live_test.go` (MmApply3's): `TestATimedOutPutIsSettledOnlyByItsAnswer` now holds the end reader
  (`holdEndReader`), since the ends step otherwise applies its stored end and consumes the session's scripted put;
  the test keeps its meaning (the mark step's own settlement of a stored end).
- Tests (new): `marks_ends_live_test.go` (helpers + 4 tests), `marks_endkeys_live_test.go`, `marks_echo_live_test.go`,
  `marks_ends_pending_live_test.go`, `marks_ends_full_live_test.go`.

## Tests (`-tags natslive -parallel 1 -count=1 -v`, by name; shared tree for the first four, copy for the rest)
| Test | Last result |
| --- | --- |
| TestAnEndBDeletesNoCopy | PASS 5.90s |
| TestAnEndKeyAppliesAfterAnyStop | PASS 14.50s |
| TestAReplayedEndChangesNothing | PASS 10.25s |
| TestAReplayedEndRetiresOnlyItsSnapshot | PASS 8.78s |
| TestAnOwnerEndKeyAppliesOnlyWhereItsHeadersPass | PASS 13.16s (an earlier 259 s run was three planted messages sharing one Nats-Msg-Id, deduplicated; fixed) |
| TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass | PASS 14.48s (incl. withheld keys deleted at keep across a restart) |
| TestEveryAnswerEchoesItsRequest | PASS 10.01s |
| TestAnEndOfAPendingSessionWaitsForTheWrite | PASS 7.23s (held record write row only) |
| TestAWrittenBackPendingViewTakesAnEndOfItsN | PASS 8.24s (new top-level split of the block's PendingWrittenBack row) |
| TestARefusedEndWriteIsRetriedInTheBackground | PASS 9.79s |
| TestAFullMarksBucketStopsNoPartition | PASS 7.79s |
| Reached mm-apply tests (copy): TestARefusedCreateOverATombstoneRestoresIt 4.72s, TestARetakeAfterAMoveBackReadsTheHeads 4.76s, TestAReplayedRefusedMarkIsAnsweredEndedWhileItsEndStands 4.73s, TestAWrittenBackPendingViewTakesItsStoredEnd both rows 4.79/4.76s, TestATimedOutPutIsSettledOnlyByItsAnswer 5.62s (after the end-reader hold and the end (c) change below) | PASS |

Red: none of these was seen failing first: the code was written before the tests (departure from TDD). Each still
needs its red through its named control or a one-off mutation in the copy.

Change found by the reached tests: the end (c) check now derives from the standing view and reads the record only
where `EndCDue` answers true, so a settled mark adds no record read (the timed-out put test counts them).

## Checks
- `GOWORK=off go vet -tags natslive ./internal/fanout/scan/ ./internal/fanout/store/` in the copy: no output.
- `gofmt -l` on every file I changed: no output.
- Shared tree vet: not clean at my last look only because of MmWakes' in-progress edits (`p.noteCopyAges`,
  `o.wakes` undefined at that time); not re-run.
- No control written yet; `git apply --check` over controls/ not re-run.

## Not done (in order of the block)
1. Tests not written: TestEndCIsCheckedAtEachAcceptedHead, TestALossMarkSessionsOwnRetirementEndsItsMarkByC,
   TestAnEndCWhenTheSessionRetiresItsContexts, TestNoEndCFromACollectedOrUndecodableHead,
   TestEndCIsDerivedAgainAtStartAndTakeover (end (c) code exists; `fanouttest.HeadContext.Retire` gives an own
   retirement, a head with `Retirement` set gives a requested one), TestAnOlderEndBBesideATakeLeavesTheRecordStanding,
   TestTheEndReaderReadsAgainAtEachReset (store and scan halves, incl. CR66 and the two-lost-deliveries row),
   TestTheEndReaderReadsOnlyEndKeys, TestTheEndKeyKeepCountsFromTheAnswer, TestAPendingRetakeStopsTheEndedRecordsDelete,
   TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey, TestACOrMRecordGoesAStreamsAgeAfterItsEnd,
   TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge, TestATombstoneGoesAfter96Hours, the `answered.` row of
   TestEveryMarkListingPages; the timed-out-put row and the held live-head replay row of
   TestAnEndOfAPendingSessionWaitsForTheWrite; the echo test's "(a) held, replaced by (b)" row; the op test's restore
   row (`mm-vowner-op-delete-unread`).
2. Deferred mm-apply rows: owner-check end (a)/(b) rows + `mm-vrecord-end-waits-decode`,
   TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry, the absence-check row where a new end removes the
   retained (b).
3. Every control of the block (none written), then `git apply --check` over controls/ and re-cuts of any control my
   edits moved (partition.go, marks_loop.go, owed.go hunks; mm-apply's controls near `serveMarks`/`Start`/`decide`
   may need re-cutting).
4. Code gaps against the block: `prior_ends` entries are not pruned by record writes once their end key is deleted;
   the end retry list processes ends serially on one goroutine (a write whose resends never settle holds later ends);
   partition 0's purge of earlier-identity answered keys before writing `ends-identity` is left to mm-restore (the
   walk purges them once both records name the current identity).
5. Shared-tree vet and the named tests again once MmWakes' scan edits build; Gazelle for the new files (caller).

## Second worker (MmEndsB) — in progress
Scratch copy: `/legion/scratch/tmp/impl9512/mmendsB.M8cw/repo` (the shared tree's `packages/envoy` copied at 01:0x,
`GOWORK=off`); `mmendsB.M8cw/ctl.sh` is the control helper (save / make / prove / run), as the first worker's.
Shared tree at start: `go vet -tags natslive ./internal/fanout/...` prints nothing.
- Re-cuts (header kept, each proven in the copy and reversed):
  `mm-vmail-count-every-key` (the listing now sits before `l.mu.Lock()`, the views loop dropped) →
  `marks_stats_live_test.go:80: from the owner's start: MarkStats names the standing marks [{Session:ends-identity ...}
  {Session:fanout-fence ...} ...], want [{Session:ses_count_first_0 ...} ...]` (FAIL 17.71s);
  `pending-absence-retires` (the pending check dropped, the absence hold kept) →
  `resolver_live_test.go:886: the owner requested 1 retirements of the pending session's absent context, want none`
  (FAIL 6.51s).
- `TestEndCIsCheckedAtEachAcceptedHead` (new, `marks_endc_live_test.go`), shared tree, PASS: unanswered row 18.31s,
  Lost row 6.82s, refused-raise row 5.69s, void rows fenced absent 6.57s / undecodable 6.10s. The unanswered row holds
  the views hand-off (`MarksHooks.HoldViews`, set once `OnDecided` sees the loss-mark head) until
  `UndecodedAuthorityHead` has withheld the part read, so the check that head queues cannot read and keep the decode
  first; the binding's own context retires during that hold, so the first check already weighs it. The 13 s window
  is past one part read's own wait (10 s). Code existed (first worker); red through the named controls:
  `mm-ends-c-skips-unanswered` → `marks_endc_live_test.go:358: while the loss-mark head's authority read does not
  answer: the record of ses_endc_unanswered_0 is {... Ended:0x... Version:2 ...} (found true), want it standing`;
  `mm-ends-c-holds-void` → `marks_endc_live_test.go:375: beside a void loss-mark head: 5s on, the record of
  ses_endc_void_0 is {... Ended:<nil> ...}, want it ended (c) at N 1` (both void rows); `mm-ends-c-only-on-change`
  (check only where the context's status or change in force moved) → `marks_endc_live_test.go:391: testwait: ...
  an_own_retirement_that_keeps_Lost,...: gave up waiting for the record of ses_endc_lost_0 ended (c)`.
- `TestALossMarkSessionsOwnRetirementEndsItsMarkByC` (new, same file), shared tree, PASS 11.52s: four sessions with a
  loss mark over their one context (committed status unknown); one retires (own, keeping Lost) while A runs, one while
  A is stopped (past its marks) and B starts, one after B crashes (past every source) and C takes over; each ends (c)
  and its committed status stays unknown; the fourth's loss-mark context retired by an owner's request stays marked.
  Red through its named controls (in the copy, reversed): `mm-vmail-c-forwarding-only` (a stored own retirement
  counts only where the heads view's status reads retired, in `endCHeads`) → `marks_endc_live_test.go:452: testwait:
  TestALossMarkSessionsOwnRetirementEndsItsMarkByC: gave up waiting for the record of ses_lossc_running_0 ended (c)`;
  `mm-vmail-c-reject-lost` (`marks.HeadLifeOf` answers RetiredOwn only with no Lost; a patch of mm-rules' file, as its
  controls are) → the same line `:452`.
- `TestAPendingRetakeStopsTheEndedRecordsDelete` (new, `marks_removals_live_test.go`), shared tree, PASS 12.58s: keeps
  2 s; the retake's put scripted (`putScripts`, copy only, every resend Unknown) after the end (a) applied; the view
  stays `PendingOwnPut` past the end key's delete and the record's clock, the ended record kept at its revision; the
  put landed (`putScript.land`), the next resend's 10071 and read apply it: answered applied, standing at N 2. Red
  through `mm-vcopy-delete-while-pending` (the sweep takes a pending view over an ended record as ended, no view
  check) → `marks_removals_live_test.go:167: while the retake's put is pending the ended record is {...} at 0 (found
  false), want it kept at 5` (FAIL 9.23s).
- `TestEveryMarkListingPages`' `answered.` row (store, `marks_live_test.go`): run after the AnyFanoutKey row (which
  asserts no answered key), it plants an owner's and an operator's answered key of three own and two other-partition
  sessions; `ListOwnAnswered` pages and holds the own six alone. PASS in the copy (row 0.02s, test 4.03s): the shared
  tree's store tests did not build at that moment (`internal/fanout/fanouttest/retire.go:59:15: owner.RetireEnd
  undefined`, another worker's file). Red by a one-off mutation in the copy (`.op` answered keys filtered out of
  `ListOwnAnswered`) → `marks_live_test.go:738: the listing holds [...ses_listing_0 ...ses_listing_1 ...ses_listing_6],
  want the partition's own answered keys [... .op ...] alone`; reversed.
- `TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry` (new, `marks_absence_live_test.go`, deferred from
  mm-apply), shared tree, PASS: absence row 10.61s, end (b) row 7.42s. First run FAILED both rows on the test, not the
  code: the proxy's refusal (`StaleAnswers` with a 10077 answer) replaces the stream's answer, so the stream still
  keeps each "refused" request (`once room freed the owner requested map[...:[4 4]]`). Departure from "no retirement
  request is stored": the rows now count what the owner sends once room frees (`RecordPublishes` on the request
  subject): none in the absence row; a new send, its stored request naming the head revision, in the end (b) row. Row
  1 is the architect's plan v60 form: an end (b) of binding 2 (older than the standing 3) replaces the owner's key, the
  record stays standing with binding 2's entry and binding 1's gone. Controls written (both beyond the Verification's,
  named by mm-apply's block for this test): `mm-apply-absence-retry-unchecked` → `marks_absence_live_test.go:374: once
  room freed the owner sent 1 retirement requests, want none: the core no longer owes the context's` (FAIL 9.60s);
  `mm-apply-endb-retry-checked` (see below).
- `TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext`, new row "a release a new end removes" (deferred
  from mm-apply), shared tree, PASS 15.89s (the other rows in the same run: 11.39s, 8.17s, 21.85s, 12.49s): record
  standing at binding 3 with binding 1's end (b) applied 48 h after start; two binding-1 contexts; the first's release
  read answers past the limit (released before its bound at 120 h), the second's read held at the proxy; an end (b) of
  binding 2 replaces the key (binding 1's entry gone); the held read then answers, after the new view; past three
  bounds neither context is requested.
  `mm-apply-endb-retry-checked` → `marks_absence_live_test.go:401: testwait: ...an_end_(b)'s_request,_the_session_marked_anew:
  gave up waiting for the end (b)'s request sent again once room frees` (FAIL 90.68s).
  The new absence-check row, red by a one-off mutation in the copy (the core's `setView` keeps `released`) →
  `marks_absence_live_test.go:321: the owner requested map[ab28...:[4]] past three bounds, want the released context and
  the one whose read answered late held` (FAIL 12.60s); reversed.
- `TestTheEndReaderReadsAgainAtEachReset` (store), new row "a deposed owner's pull takes the one end put after the
  start": the only end put after the reader's start is taken by a stolen pull; with CheckEvery at its default
  (1 min) only the reset once the longest pull expiry has passed delivers it; asserts taken within 10 s. Shared tree
  PASS 11.00s. Control written: `mm-vmail-reset-takeover-only` (`ReadEnds` starts `run` with no expiry reset).
- `TestEveryMarkListingPages` in the shared tree once it built again: PASS 8.59s (answered row 0.03s).
- Checks at the end of this turn: `gofmt -l` on my five changed test files prints nothing; `go vet -tags natslive
  ./internal/fanout/scan/ ./internal/fanout/store/` prints nothing (last run after the store row);
  `git apply --check` over `controls/` on the shared tree: 762 patches, 2 fail, neither mine nor in a file I edit:
  `mm-vcopy-cr27-reconciled-before-gen` (scan/marks_zero.go, MmZero's) and `pending-blocks-retire-requests`
  (scan/hold.go).

### Second worker: files changed
- `scan/marks_endc_live_test.go`: helpers `authorityOf`, `loseHead`, `retireLost`, `requireUnknown`,
  `awaitEndCWithin`; tests `TestEndCIsCheckedAtEachAcceptedHead`, `TestALossMarkSessionsOwnRetirementEndsItsMarkByC`.
- `scan/marks_removals_live_test.go`: `TestAPendingRetakeStopsTheEndedRecordsDelete`.
- `scan/marks_absence_live_test.go`: row "a release a new end removes", `fullAnswer`, `refuseRetirements`,
  `TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry`.
- `store/marks_live_test.go`: `answered.` row of `TestEveryMarkListingPages`.
- `store/end_reader_live_test.go`: deposed owner's pull row of `TestTheEndReaderReadsAgainAtEachReset`.
- `controls/` new: `mm-ends-c-skips-unanswered`, `mm-ends-c-holds-void`, `mm-ends-c-only-on-change`,
  `mm-vmail-c-forwarding-only`, `mm-vmail-c-reject-lost`, `mm-vcopy-delete-while-pending`,
  `mm-apply-absence-retry-unchecked`, `mm-apply-endb-retry-checked`, `mm-vmail-reset-takeover-only`; re-cut:
  `mm-vmail-count-every-key`, `pending-absence-retires`. No production code changed this turn.

### Second worker: still to do (stopped at the request budget)
1. Rows not written: the tombstone test's deposed-owner row (CR6); TestAnEndOfAPendingSessionWaitsForTheWrite's
   timed-out-put row and held live-head replay row; the echo test's "(a) held, replaced by (b)" row; the op test's
   restore row; TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey's restore row (an `.op` key lost, its answered key
   purged); TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge's rows (first walk after a new envoy_fanout identity,
   a scheduled delete cancelled by a replaced answer and by a new envoy_session_ends identity) with
   `mm-ends-delete-without-reread`.
2. Controls not written: `mm-vmail-end-b-deletes-copy`, `mm-vmail-ends-as-messages`, the `mm-vowner-op-*` (8) and
   `mm-vowner-owner-end-*` (2), `mm-vmail-takeover-waits`, `mm-vmail-stop-on-end-refusal`, `mm-vcopy-delete-before-key`,
   `mm-vcopy-delete-before-keep`, `mm-vcopy-delete-on-absent-key`, `mm-vcopy-keep-lost-op`. Designs considered:
   stop-on-end-refusal = a refused end write that stalls the partition's goroutine in `serveMarks`; takeover-waits =
   the activation (`loadViews`) waiting, bounded at 20 s, for an ended copy's record to read ended.
3. The by-name run of every mm-ends test in the shared tree (item 4): only the tests listed above were run there this
   turn.
- `mm-vmail-reset-takeover-only` proven (copy, reversed) → `end_reader_live_test.go:159: the stolen end key was taken
  1m1.653876879s after the reader's start, want it at the reset once the longest pull expiry has passed, before the
  first check of the stream's tail a minute on` (FAIL 72.48s).

### Second worker, second turn (Main: the "still to do" in order)
- Main accepted the refused-retirement departure (counting the owner's sends, since the proxy refuses only the
  answer and the stream keeps each "refused" request).
- `TestATombstoneGoesAfter96Hours` split into two rows (the existing body unchanged as `tombstonesGoAtTheirKeep`) and
  the deposed-owner row (CR6) added: a tombstone past A's keep, A's purge held at `BeforeTombstonePurge`; A's proxy
  frozen and its liveness key deleted (as its age would, sooner); B takes over (default keeps, so B purges nothing);
  the purge released, then the proxy thawed: the purge reaches the stream with A still holding itself the owner and
  is refused; the tombstone stands. Shared tree PASS 12.05s (the first cut, waiting for the liveness age, took 24.22s).
  Red through mm-store's `mm-store-purge-no-owner-condition` (the row's control, the owner batch) →
  `marks_removals_live_test.go:300: after the deposed owner's held purge the copy is {...} (found false), want the
  tombstone standing` (FAIL 9.93s).
- `TestAnEndOfAPendingSessionWaitsForTheWrite` split into three rows (the existing body unchanged as
  `endWaitsForAHeldPut`), two added: "the mark's put sent again" (the create's put scripted copy-only and Unknown on
  every resend; the end (a) taken while it is resent: no answer for 3 s and no record; the put landed, the next
  resend's 10071 applies the mark, the end then applies, ended (a)) and "the live-head replay before the end reader"
  (a written-back view with a live head, the end reader held by `BeforePull`; the owner's retry at N 1 replays and
  writes the record ended by the stored end (a), answered ended; the reader released, the end key's application
  leaves the record at its revision). The first run of the resent row failed on the test: the mark was sent before
  the heads view held the context, so its job set the view back with no write and the end was answered absent; the
  row now waits for the registration marker and the scripted first put (`script.count(askedWrite) == 1`). The
  shared tree's scan tests did not build at that moment (`marks_recovery_live_test.go:147:116: undefined:
  listenerwire`, another worker's file), so the rows ran in the copy: PASS held 9.96s, resent 13.22s, replay 8.59s.
  Red: `mm-vcopy-ended-no-write` (the row's control, existing) → `marks_ends_pending_live_test.go:124: after the replay
  the record is {...} (found false), want the written-back mark ended by the end (a) at N 1` (FAIL 7.63s).
  `mm-vcopy-end-against-no-record` (existing) also fails the resent row → `marks_ends_pending_live_test.go:83: while the
  mark's put is sent again: fan-out answered the end key ... {... Absent:true ...}, want no answer` (FAIL 5.95s).
- Files changed this turn: `scan/marks_removals_live_test.go` (tombstone test split, `deposedTombstonePurge`,
  topology import), `scan/marks_ends_pending_live_test.go` (pending test split, `endWaitsForAResentPut`,
  `endAfterTheLiveHeadReplay`, store/testnats imports). `gofmt -l` on both prints nothing; `go vet -tags natslive
  ./internal/fanout/scan/` printed nothing before the other worker's `marks_recovery_live_test.go` broke the package.
  A diagnostic print used once in the copy's `marks_ends.go` was restored from the workspace.

### Second worker: still to do (stopped at the request budget, second turn)
1. Rows: the echo test's "(a) held, replaced by (b)" row; the op-key test's restore row; the ended-record test's
   restore row (an `.op` key lost); the crash test's identity and replaced-answer rows with
   `mm-ends-delete-without-reread`.
2. Controls: `mm-vmail-end-b-deletes-copy`, `mm-vmail-ends-as-messages`, the `mm-vowner-op-*` (8) and
   `mm-vowner-owner-end-*` (2) (Main: read the block's and Verification v17's text for each and break exactly the rule
   it names), `mm-vmail-takeover-waits`, `mm-vmail-stop-on-end-refusal`, `mm-vcopy-delete-before-key`,
   `mm-vcopy-delete-before-keep`, `mm-vcopy-delete-on-absent-key`, `mm-vcopy-keep-lost-op`.
3. The by-name run of every mm-ends test in the shared tree, once its scan tests build again; the pending test's rows
   in particular ran only in the copy.

### Second worker, third turn
- Departure from Main's order: with few requests left in this run I wrote controls (two calls each) before the
  remaining rows, each of which needs a longer write-and-debug loop; the rows stay first on the list.
- `mm-vmail-end-b-deletes-copy` (writeEnded writes a tombstone of the record an end (b) ended in place of its copy;
  one rule) proven in the copy, reversed → `marks_ends_live_test.go:193: after the end (b) the copy is {Record:<nil>
  Tombstone:0x... ...} (found true), want the ended record's copy and no tombstone` (FAIL 9.73s).
- `mm-vmail-ends-as-messages` (the end reader's take drops an end stored longer ago than ENVOY_NOTIFICATIONS' age;
  one rule) cut into `controls/` (applies to the shared tree and the copy); its proof against
  TestAnEndKeyAppliesAfterAnyStop was running when this run stopped (see the line below if recorded).
- Agreed with MmRestoreB (block mm-restore): it splits TestARefusedEndWriteIsRetriedInTheBackground into rows "the owner
  that refused it" (the existing body) and "a takeover" in my file; `mm-vmail-drop-refused-end`'s header may need its
  run regex narrowed to the first row afterwards.
- Still to do (in Main's order): the four rows listed above; the controls `mm-vowner-op-*` (8),
  `mm-vowner-owner-end-*` (2), `mm-vmail-takeover-waits`, `mm-vmail-stop-on-end-refusal`, the four ended-record
  controls, `mm-ends-delete-without-reread`; then the by-name run of every mm-ends test in the shared tree.
- `mm-vmail-ends-as-messages` proven in the copy, reversed → `marks_ends_live_test.go:168: testwait:
  TestAnEndKeyAppliesAfterAnyStop: gave up waiting for fan-out's answer to the end key
  end.theorem-session.ses_after_stop_0.op` (FAIL 91.31s; the later `rig_live_test.go:224` line is the cleanup after the
  deadline, a partition stopped by its copy fence once the test's time ran out).
- Agreed with MmRestoreC (block mm-restore): it splits TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge and
  TestTheEndKeyKeepCountsFromTheAnswer into rows (existing bodies unchanged as named funcs) and appends its CR71/CR72
  rows with its controls `mm-vcopy-cr71-*`, `mm-vcopy-cr72-no-reanswer`. mm-ends' own crash-test rows come after
  theirs. If the split moves `marks_removals_live_test.go:65/:67`, re-prove `mm-vcopy-keep-from-write` and
  `mm-vcopy-never-delete-end-key`.

## Third worker (MmEndsC) — in progress
Scratch copy: `/legion/scratch/tmp/impl9512/mmendsC.x8UM/repo` (the shared tree's `packages/envoy`, rsynced at 02:1x;
`GOWORK=off`); `mmendsC.x8UM/ctl.sh` is the control helper (sync / save / make / prove / run), as MmEndsB's.
- Shared tree at start: `go vet -tags natslive ./internal/fanout/scan/ ./internal/fanout/store/` prints nothing.
- `mm-ends-drop-new-identity` (MmEnds' header, its run command now MmZero's row; at MmZero's request): in
  `applyKeyed`, an end under an identity the adapter has not read is dropped. Proven in the copy, reversed →
  `marks_zero_ends_live_test.go:172: gave up after 15s waiting for the end key answered once the adapter reads the new
  identity; last read: false` (`--- FAIL: TestAnEndsOnlyNewIdentityGatesNothing/an_end_the_reader_takes_under_the_new_identity_before_the_adapter_reads_it_is_answered_once_the_adapter_does (37.90s)`).
- Echo row "the owner's (a) of N held, replaced by (b) of N" (`TestEveryAnswerEchoesItsRequest`,
  `marks_echo_live_test.go`): session `ses_echo_held` marked by fanout-a; fanout-b runs with `fanouttest.MarkHooks`;
  the end (a)'s record write held (`HoldRecordWrite`) while the owner replaces its key by (b) of N; released: the
  delayed answer to (a) echoes (a), ended (a), then (b) is answered with its own echo, ended (b). Shared tree PASS
  13.31s (whole test). Passed at its first run (the code existed); red still to show.
- After MmRestoreC's split (TestTheEndKeyKeepCountsFromTheAnswer's old body now row "an end key answered late",
  `endKeyAnsweredLate`), both keep controls re-proven in the copy (synced from the shared tree, which built), reversed;
  their patches touch scan code alone and their headers stay valid: `mm-vcopy-keep-from-write` →
  `marks_removals_live_test.go:80: the end key is gone 3.013531484s after its answer, before EndKeyKeep 5s counted from
  the answer` (FAIL 28.99s); `mm-vcopy-never-delete-end-key` → `marks_removals_live_test.go:82: testwait:
  .../an_end_key_answered_late: gave up waiting for the end key's delete EndKeyKeep after its answer` (FAIL 95.89s).
- Echo row red by a one-off mutation in the copy (the end answer's echo case taken from the end key read at answer
  time), reversed → `marks_echo_live_test.go:115: the delayed answer to the held end (a) is {Session:ses_echo_held_0
  Echo:{Key:end.theorem-session.ses_echo_held_0 BindingGeneration:1 N:1 Case:b} ...}, want its own echo {... Case:a},
  ended (a) at N 1` (FAIL 26.02s).
- `TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey` split into rows (agreed with MmRestoreC, who adds its CR72 row
  after mine): "its clock and its key" (the existing body, unchanged, in `endedRecordGoesAtItsClockAndKey`), "its key
  answered after its clock" (the end answer's publish acknowledgement delayed 3 s by `testnats.Proxy.SlowAnswers`, so
  the key's keep counts from an answer 3 s after the ended write: the record passes its own clock and waits for the
  key's delete) and "an .op key a restore lost" (an operator's end (b) applied, fan-out stopped, envoy_session_ends
  restored from a backup taken before the .op put under a new identity, restarted: partition 0 purges the answered key
  of the earlier identity and the record goes at its own clock, EndKeyKeep after the write that ended it, not earlier
  and at most 3 s later; tombstone case (b) at the record's N). Shared tree: rows 1 and 2 PASS 20.27s / 20.68s (pod
  loaded), row 3 PASS 17.69s (a first cut, restored under the running owner, took 27.62s in the loaded shared tree and
  11.54s in the copy; see the hang below).
- Controls cut and proven in the copy, reversed: `mm-vcopy-delete-before-key` (sweepRecords without the end key check)
  → `marks_removals_live_test.go:211: the ended record went while its end key at 1 stands, whose keep counts from the
  answer 3s after the write` (FAIL 11.78s); `mm-vcopy-delete-before-keep` ((a)/(b) records without their own clock) →
  `marks_removals_live_test.go:252: the record of the lost .op key went 1.206268438s after the write that ended it,
  before EndKeyKeep 5s` (FAIL 9.61s); `mm-vcopy-delete-on-absent-key` (an (a)/(b) record whose two end keys read absent
  deleted at once) → `marks_removals_live_test.go:252: the record of the lost .op key went 1.063521732s after the write
  that ended it, before EndKeyKeep 5s` (FAIL 11.45s).
- Seen once, not fixed (not in my files' scope to diagnose further): with `mm-vcopy-delete-before-keep` applied and
  envoy_session_ends restored under a running owner, the ends goroutine stayed blocked over a minute in
  `sweepRecords` → `endKeyNames` → `Marks.ReadEndKey` → `bus.Client.LastBySubject` (a leader read sent while the
  stream was being restored got no answer and was not bounded), so the step stopped. Row 3 now restores while fan-out
  is stopped. [INFERENCE] the same unbounded read could stop the ends step whenever a read of envoy_session_ends meets
  a restore in flight.
- `mm-vcopy-keep-lost-op` (endKeyNames: an operator's key that reads absent holds a record ended (b)) → 
  `marks_removals_live_test.go:249: testwait: .../an_.op_key_a_restore_lost: gave up waiting for the delete of the
  lost .op key's record at its own clock ...; last read: true` (FAIL 70.49s; the later `rig_live_test.go:223` line is
  the cleanup after the deadline).
- `mm-ends-one-reset-per-tail` re-cut at Main's request (header kept; MmEnds' `current` field moved its hunk) and
  proven in the copy, reversed → `end_reader_live_test.go:186: testwait: TestTheEndReaderReadsAgainAtEachReset/
  the_delivery_and_the_first_forward_reset's_both_lost: gave up waiting for the lost end key taken after a forward reset
  ...; last read: 0` (the three later rows then fail for the used-up deadline, as before).
- `TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge`: four rows added after MmRestoreC's two (agreed with it):
  "the first walk before any answer at a plain start" and "... after a new identity of envoy_fanout"
  (`walkBeforeAnyAnswer`: owner A crashes between an end key's delete and its answered key's purge; a second marked
  session's end key is put while stopped; in the second row envoy_fanout is then restored from a backup holding the
  answered key under a new identity; B's first walk, held at `BeforeAnsweredWalk(initial=true)`: the second end is not
  answered for 2 s and the answered key stands; released: the answered key is purged, the second end answered ended
  (a), the first not answered again); "a scheduled delete cancelled by a replaced answer" (the answered key rewritten
  with answered_at an hour later, same end_seq and identity, before the keep: past the scheduled keep + 2 s the end key
  and the replaced answered key stand); "a scheduled delete cancelled by a new identity of envoy_session_ends"
  (envoy_session_ends restored from a backup taken before the end key's put, under a new identity, and the owner puts
  its end again at the same sequence: past the earlier answer's keep + 2 s the new put stands). Shared tree PASS: 11.93s,
  13.03s, 14.94s, 21.43s. Passed at their first run (code existed); red still to show (`mm-ends-delete-without-reread`
  for the last two; a one-off mutation for the walk rows).
- `TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass` split into rows: "its header block and a restart" (the existing body,
  unchanged, in `opKeysAtTheirHeaders`) and "a restore between a withhold and its keep" (`opKeyWithheldAcrossARestore`,
  on a `clocktest.Fake` so no keep passes while the stream is restored and the adapter reads the new identity only once
  the clock passes its minute: two direct-get answers aimed at .op keys are withheld, the second after a backup of
  envoy_session_ends; the stream is restored from the backup under a new identity; the owner's end key of a third
  session takes the second withheld key's sequence; past that key's keep the unanswered key at the remembered sequence
  stands; after the clock passes the adapter's minute it is answered ended (a) and still stands when answered; the
  first withheld key, found again from sequence 1 under the new identity, is deleted). Shared tree PASS: 16.86s and
  12.81s. Passed at its first run; red through `mm-vowner-op-delete-unread` (below).
- `mm-vowner-owner-end-empty-block` (CheckOwnerEndKey passes an empty block; patch of listenerwire's
  stored_header_block.go, as every vowner header control) proven in the copy, reversed → vectors:
  `stored_header_block_test.go:52: a no_hdr answer, which holds no block: CheckOwnerEndKey("") = <nil>, want refused
  true`; then `marks_endkeys_live_test.go:145: nohdr: fan-out answered the end key end.theorem-session.ses_owner_key_nohdr_0
  with {... Ended:...}, want no answer` (FAIL 14.20s).
- `mm-vowner-owner-end-id-form` (no check of the Nats-Msg-Id's form) → vectors: `stored_header_block_test.go:52: an
  upper-case id: CheckOwnerEndKey(...) = <nil>, want refused true` (and four more id rows); then
  `marks_endkeys_live_test.go:145: form: fan-out answered the end key end.theorem-session.ses_owner_key_form_0 with
  {... Ended:...}, want no answer` (FAIL 9.35s).
- `mm-vowner-op-no-expected-header` (CheckOperatorEndKey without its presence check of
  Nats-Expected-Last-Subject-Sequence) → vectors: `stored_header_block_test.go:63: a get sent with no_hdr, which holds
  no header: CheckOperatorEndKey("") = <nil>, want refused true` (and "a block with no header line"); then
  `marks_endkeys_live_test.go:216: nohdr, after its delete: the record of ses_op_key_nohdr_0 is {... Ended:... Version:2
  ...} (found true), want it standing at N 1` (FAIL 17.15s, row "its header block and a restart").
- `mm-vowner-op-direct-get-headers` (the operator rule admits the four direct-get headers beside its key) → vectors:
  `stored_header_block_test.go:63: the expected header once beside the four direct-get headers:
  CheckOperatorEndKey(...) = <nil>, want refused true`; then `marks_endkeys_live_test.go:206: headers: fan-out answered
  the end key end.theorem-session.ses_op_key_headers_0.op with {... Case:b} ... Ended:...}, want no answer` (FAIL 11.61s).
- `mm-vowner-op-past-empty-line` (the operator rule cuts the block at its first empty line before checking) →
  vectors: `stored_header_block_test.go:63: a planted empty line: CheckOperatorEndKey(...) = <nil>, want refused true`
  (and two more past-the-empty-line rows); then `marks_endkeys_live_test.go:216: empty, after its delete: the record of
  ses_op_key_empty_0 is {... Ended:... Version:2 ...} (found true), want it standing at N 1` (FAIL 24.07s).
- `mm-vmail-drop-refused-end`: MmRestoreD split TestARefusedEndWriteIsRetriedInTheBackground into "the owner that
  refused it" and "a takeover"; the header's run command now names the first row (header edit only, not re-run).

### Third worker: checks at stop (shared tree)
- `gofmt -l` on marks_echo_live_test.go, marks_removals_live_test.go, marks_endkeys_live_test.go: no output.
- `go -C .../packages/envoy vet -tags natslive ./internal/fanout/...`: no output, exit 0.
- `git apply --check` over `controls/`: 835 patches, 1 fails, not mine: `mm-vlongstop-c-not-on-settle`
  (`patch failed: packages/envoy/internal/fanout/scan/marks_restore.go:1234`, mm-restore's file and control).

### Third worker: files changed
- `scan/marks_echo_live_test.go`: held-(a)-replaced-by-(b) row (session `ses_echo_held`, fanout-b with MarkHooks),
  doc comment, testwait import.
- `scan/marks_removals_live_test.go`: TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey split (rows above,
  `lateAnswer`, `endedRecordWaitsForALateAnswer`, `endedRecordOfALostOpKey`); TestACrashBetween... four t.Run lines,
  `answeredKeyOf`, `walkBeforeAnyAnswer`, `scheduledDeleteCancelledByAReplacedAnswer`,
  `scheduledDeleteCancelledByANewEndsIdentity`; bytes import.
- `scan/marks_endkeys_live_test.go`: TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass split, `opKeyWithheldAcrossARestore`;
  clocktest and id imports.
- `controls/` new: `mm-ends-drop-new-identity`, `mm-vcopy-delete-before-key`, `mm-vcopy-delete-before-keep`,
  `mm-vcopy-delete-on-absent-key`, `mm-vcopy-keep-lost-op`, `mm-vowner-owner-end-empty-block`,
  `mm-vowner-owner-end-id-form`, `mm-vowner-op-no-expected-header`, `mm-vowner-op-direct-get-headers`,
  `mm-vowner-op-past-empty-line`, `mm-vowner-op-request-info` (cut, NOT yet proven); re-cut:
  `mm-ends-one-reset-per-tail`; header narrowed: `mm-vmail-drop-refused-end`. No production code changed.

### Third worker: stopped at the request budget — still to do, in order
1. Prove `mm-vowner-op-request-info` (in controls/): `cd mmendsC.x8UM && ./prove2.sh mm-vowner-op-request-info
   '^TestCheckOperatorEndKeyVectors$' '^TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass$/its_header_block_and_a_restart$'`.
2. Cut and prove, headers already written in `mmendsC.x8UM/h-<name>.txt` (designs):
   `mm-vowner-op-delete-unread` (store/end_reader.go DeleteEndKeyAt deletes by sequence with no ReadEndKeyAt; row
   "a restore between a withhold and its keep"); `mm-vowner-op-direct-get` (applyKeyed reads an .op key's block by
   `$JS.API.DIRECT.GET.KV_envoy_session_ends` {"seq":N} on p.client's connection, under a 5 s bound, headers re-encoded);
   `mm-vowner-op-withheld-kept` (removalsDue drops its withheld loop); `mm-vowner-op-forget-on-restart` (removals gets
   `since` = time.Now() at init; withhold keeps no key stored before it); `mm-ends-delete-without-reread`
   (scheduledDelete: no fresh read of the answered key, DeleteEndKeyAt at a.EndSeq under the identity
   StreamStatus(endsKVStream) reads now with zero StoredAt, then purge at a read's revision; rows "a scheduled delete
   cancelled by ..."); `mm-vmail-stop-on-end-refusal` (applyEnd's `out.full` case calls `l.p.Close()`);
   `mm-vmail-takeover-waits` (MarksGate.MarksOn holds while `restore.full`, the reconcile's forward write refused for
   room).
3. Red for the walk rows of the crash test (one-off mutation in the copy: the activation's answered walk skipped).
4. The by-name run of every mm-ends test in the shared tree, one at a time, `-tags natslive -parallel 1 -count=1`,
   recording each pass line and time (not started this turn; only the tests above were run there).

### Third worker: the blocked ReadEndKey (Main's request) — root cause, no fix made
- Where it blocked: `sweepRecords` → `endKeyNames` → `store.Marks.ReadEndKey` → `store.ReadLast` →
  `bus.Client.LastBySubject` → `leaderStoredMessage` → `bus.Bounded`, for over a minute, with envoy_session_ends being
  restored under the running owner (seen once, with `mm-vcopy-delete-before-keep` applied; that run's log was
  overwritten by its re-proof, so the stack above is from the report line written at the time).
- That read is bounded: `leaderStoredMessage` runs under `Client.requestBound`, which, with no deadline on ctx, waits
  `Client.jetStreamWait()` = the client's `WithRequestWait`, else `bus.RequestTimeout` (10 s). Production's pinned
  client (`store.DialPinned`) sets no request wait, so production gives up after 10 s. The rig's pinned client is dialled
  with `bustest.AnsweredOnTheWallClock(t)` → `bustest.Answered` → `bus.WithRequestWait(left)`, `left` = the time to the
  test's give-up, so in tests the same read waits the whole test budget. The block was a request the restore left
  unanswered, waiting the rig's budget; in production it would fail after 10 s and the sweep would read again.
- Reads and writes in the mark path with NO bound of their own when ctx has none (found by reading, not reproduced):
  `bus.JetStreamAPI`'s guard requests (`bus/subject_guard.go:148` STREAM.INFO in `subjectListed`, `:170` STREAM.MSG.GET in
  `lastOnSubject`) send on `api.Requests` with the caller's ctx as is. Where `Requests` is the raw `*nats.Conn` they are
  unbounded in production too: `store.Marks.api` (`store/marks.go:356`, used by `marks.go:330` the record create and
  `:489` a marks-key create, `CreateIfAbsent`), `store/heads.go:110`, `store/witness.go:65`, `store/contender.go:127`,
  and `scan/marks_zero.go:919` (MmZero's `putMarksKey`, which it bounded with `context.WithTimeout(ctx,
  js.DefaultTimeout)`). The owner's handles use `client.APIRequester()` (`store/confirm.go:144`), which goes through
  `requestConfirmed`, and the owner's batches bound each attempt by `js.Options().DefaultTimeout`
  (`owner_marks.go:194`). Bounded already: `deleteBySequence` (DeleteTimeout), `bus.Client` publishes and leader reads
  (`requestBound`), `store.streamLeader` (RequestTimeout), `directMultiLastUpTo` (RequestTimeout).
- Decision for Main (stopped before editing): (a) the one-place fix at the cause for production is `store.Marks.api`
  (and the other raw-connection `JetStreamAPI`s) on `client.APIRequester()`, or a bound inside `bus.JetStreamAPI`'s two
  guard requests when ctx has no deadline (one helper in `bus`, covering every caller); both are outside my files
  (store/marks.go is mm-restore's, bus is shared). (b) The test-only stall is the rig's `WithRequestWait(left)`; bounding
  the mark step's reads below that (e.g. js DefaultTimeout per Marks call) changes every store.Marks call site. The
  restore-under-a-running-owner row passed twice on the current code (27.62s shared, 11.54s copy): its red is not
  reproducible on demand, only with a control that reads envoy_session_ends every sweep.

## Fourth worker (MmEndsD) — in progress
Scratch copy: `/legion/scratch/tmp/mmendsD.PZ8B/repo` (the shared tree's `packages/envoy`, rsynced at the start of this
turn; `GOWORK=off`); `mmendsD.PZ8B/ctl.sh` is the control helper (sync / save / make / prove / run), as MmEndsC's.

### Item 1: the guard's two requests — already bounded; no production change
- Finding (read, then seen by a test): `bus.ReadSubjectMessage` (`bus/subject_guard.go:108-113`) already bounds both
  guard requests where ctx has no deadline: `if _, ok := ctx.Deadline(); !ok { ctx, cancel = context.WithTimeout(ctx,
  RequestTimeout) }`, before `readSubjectOnce` → `subjectListed` (STREAM.INFO) and `lastOnSubject` (STREAM.MSG.GET).
  Every path to those two requests goes through it: `ReadSubject` → `readSubject` → `ReadSubjectMessage` (also under
  the send recorder), and `CreateIfAbsent` → `ReadSubject` (before the write and after a wrong last sequence). The bound
  is in the tree's base (`jj file show -r @-` of the file is identical to the working copy), so the third worker's
  "unbounded in production too" was wrong: with no deadline each guard read gives up after `bus.RequestTimeout` (10 s),
  the package's rule for its own requests (`requestBound`'s fallback when no `WithRequestWait` is set). Its
  `bus/subject_guard.go:148`/`:170` line numbers are the current file's, so it read past the bound.
- No change to `bus/subject_guard.go`: there is nothing for the caller to tell its owners.
- Test added (it pins a bound no test pinned): `TestAGuardedCreateWithNoDeadlineGivesUpAfterRequestTimeout`
  (`bus/subject_guard_test.go`, with the fake `silentRequests`): a guarded create on `context.Background()` whose
  requester never answers, in two rows (the STREAM.INFO never answered; the STREAM.INFO answered listed and the
  STREAM.MSG.GET never answered): the unanswered request carries a deadline at most RequestTimeout away, and the create
  answers `context.DeadlineExceeded` and writes nothing. Shared tree, current code: PASS, rows 10.05s and 10.01s
  (`ok github.com/sjawhar/envoy/internal/bus 20.149s`, `-parallel 1`, so the two parallel rows ran one after the other;
  10 s each in CI).
- `putMarksKey`'s own `context.WithTimeout(ctx, js.DefaultTimeout)` (MmZero's `scan/marks_zero.go`) stays: it is not
  the same bound (it covers the whole create, both guard reads and the write, at JetStream's default, and its
  `last != 0` path does not go through the guard at all).
- Red on a build without the bound (a throwaway edit in the copy: `ReadSubjectMessage`'s five bound lines cut; the
  file restored from the shared tree after, `cmp` equal): `subject_guard_test.go:757: the unanswered request to
  $JS.API.STREAM.INFO.GUARD_REFUSED carries deadline 0001-01-01 00:00:00 +0000 UTC (set false), want one at most
  RequestTimeout (10s) away` and the same for `$JS.API.STREAM.MSG.GET.GUARD_REFUSED` (`--- FAIL` both rows, 0.00s;
  `FAIL github.com/sjawhar/envoy/internal/bus 0.316s`). On such a build the read would wait forever; the test fails at
  once on the deadline the request carries, so it does not hang.
- MmFrontier added four `l.noteEndCWait` lines in `applyEndC` (scan/marks_ends.go, at my agreement) and reports every
  controls/*.patch naming scan/marks_ends.go still passes `git apply --check` on the shared tree. Re-read marks_ends.go
  before any further edit or control cut there.

### Items 2-3: controls cut this turn (patches in `controls/`, each `git apply --check` on the shared tree and the copy)
- `mm-vowner-op-delete-unread` (`store/end_reader.go`: `DeleteEndKeyAt` deletes by the sequence alone, no
  `ReadEndKeyAt`); header MmEndsC's.
- `mm-vowner-op-withheld-kept` (`scan/marks_removals.go`: `removalsDue` without its withheld loop); run command narrowed
  to the row "its header block and a restart", whose post-restart delete it breaks.
- `mm-vowner-op-forget-on-restart` (`scan/marks_removals.go`: `removals.since` = time.Now() at init; `withhold` keeps no
  key stored before it); run command narrowed to the same row.
- `mm-vowner-op-direct-get` (`scan/marks_ends.go`: an `.op` key's block read by `$JS.API.DIRECT.GET.KV_envoy_session_ends`
  `{"seq":N}` on the pinned connection under a 5 s bound, its headers re-encoded as a block;
  `internal/nativeaccounts/nativeaccounts.go`: the crossing of that get, without which fan-out's account gets no
  responder and the build only retries the read). Departure from MmEndsC's design: the crossing, so the build reaches
  the header rule and withholds the real put as the control's text says. Run command narrowed to row 1.
- `mm-ends-delete-without-reread` (`scan/marks_removals.go`: `scheduledDelete` deletes at `a.EndSeq` under the identity
  a `StreamStatus` of `KV_envoy_session_ends` reads now, zero StoredAt, then purges at a read's revision; no fresh read
  or check); header MmEndsC's.
- `mm-vmail-stop-on-end-refusal` (`scan/marks_ends.go`: `applyEnd`'s `out.full` case calls `p.Close()`); header
  MmEndsC's.
- `mm-vmail-takeover-waits` (`scan/marks_loop.go`: `MarksOn` answers Held while the activation's listing is not
  served or any session it named is unsettled, so a forward write refused for room holds the gate). Departure from
  MmEndsC's design (hold while `restore.full`): the gate opens once the identities read, before the reconcile's forward
  write is tried, so a hold on `full` alone races the test's `awaitGate` and could pass it.

### Controls proven this turn (applied in the copy, the named command run, reversed)
- `mm-vowner-op-request-info` (MmEndsC's patch) → vectors: `stored_header_block_test.go:63: the operator's
  compare-and-set put at 0: CheckOperatorEndKey("NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n") =
  listenerwire: the operator end key's header block holds no Nats-Request-Info, want refused false` (and the put at a
  revision, and "a Nats-Request-Info beside the expected header ... = <nil>, want refused true"; `FAIL listenerwire
  0.026s`); then `marks_endkeys_live_test.go:184: testwait: TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass/its_header_block_and_a_restart:
  gave up waiting for fan-out's answer to the end key end.theorem-session.ses_op_key_zero_0.op` (`--- FAIL` 92.30s; row 2
  then failed at `:241` only for the used-up deadline; `FAIL ... scan 102.937s`).
- `mm-vowner-op-delete-unread` → `marks_endkeys_live_test.go:259: past the second withheld key's keep the unanswered end
  key at its remembered sequence 2 is gone` (`--- FAIL: .../a_restore_between_a_withhold_and_its_keep (14.03s)`).
- `mm-vowner-op-withheld-kept` → `marks_endkeys_live_test.go:215: testwait: TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass/its_header_block_and_a_restart:
  gave up waiting for headers: the withheld key's delete at its keep after the restart 30s before the test binary's
  deadline; last read: true` (`--- FAIL` 96.01s; the later `rig_live_test.go:223` line is the cleanup after the
  deadline).
- `mm-vowner-op-forget-on-restart` → `marks_endkeys_live_test.go:215: testwait: TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass/its_header_block_and_a_restart:
  gave up waiting for headers: the withheld key's delete at its keep after the restart 30s before the test binary's
  deadline; last read: true` (`--- FAIL` 91.60s; fanout-b withheld the key again in its log and kept it nowhere).
- `mm-vowner-op-direct-get` → `marks_endkeys_live_test.go:184: testwait: TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass/its_header_block_and_a_restart:
  gave up waiting for fan-out's answer to the end key end.theorem-session.ses_op_key_zero_0.op` (`--- FAIL` 91.11s); the
  log shows the build reached the header rule: `an end key fails the end reader's header rule ... key=end.theorem-session.ses_op_key_zero_0.op
  seq=1 error="listenerwire: the stored header block holds Nats-Subject, a header of a direct get's answer"`, and no
  failed read.
- `mm-ends-delete-without-reread` → `marks_removals_live_test.go:693: the end key at 1 went at the keep of an answer
  since replaced` and `:696: past the replaced answer's keep answered.theorem-session.ses_replaced_answer_0 reads ""
  (found false), want the replaced answer ...` (`--- FAIL .../a_scheduled_delete_cancelled_by_a_replaced_answer
  (25.74s)`); `marks_removals_live_test.go:727: the end put again under the new identity at 1 went at the keep of the
  earlier identity's answer` (`--- FAIL .../a_scheduled_delete_cancelled_by_a_new_identity_of_envoy_session_ends
  (14.69s)`).
- `mm-vmail-drop-refused-end` (re-run against the row its header now names) → `marks_ends_full_live_test.go:56: testwait:
  TestARefusedEndWriteIsRetriedInTheBackground/the_owner_that_refused_it: gave up waiting for fan-out's answer to the end
  key end.theorem-session.ses_end_refused_0 30s before the test binary's deadline` (`--- FAIL` 93.69s).

### Item 4: the crash test's two walk rows, red by a throwaway change in the copy (reversed)
- Change (`mmendsD.PZ8B/mut/walk-async.patch`, applied with `git apply` in the copy, then `git apply -R`): the activation's
  first answered walk runs on a goroutine of its own (`e.walked`/`e.walkAt` set first), so the ends step answers ends
  before the walk has read the answered keys.
- `marks_removals_live_test.go:647: while the first walk is held: fan-out answered the end key
  end.theorem-session.ses_walk_other_0 with {... Echo:{Key:end.theorem-session.ses_walk_other_0 BindingGeneration:1 N:1
  Case:a} ... Ended:0x... ...}, want no answer` in both rows (`--- FAIL .../the_first_walk_before_any_answer_at_a_plain_start
  (19.30s)`, `--- FAIL .../the_first_walk_before_any_answer_after_a_new_identity_of_envoy_fanout (15.71s)`).
- `mm-vmail-takeover-waits` → `marks_ends_full_live_test.go:85: testwait: TestAFullMarksBucketStopsNoPartition: gave up
  waiting for the marks gate to answer On 30s before the test binary's deadline; last read: {Full:true}` (`--- FAIL`
  93.40s; the later `rig_live_test.go:223` line is the cleanup after the deadline). The gate's last answer `Held{Full:true}`
  shows the hold came from the forward write refused for room.
- `mm-vmail-stop-on-end-refusal`, first cut (applyEnd's `out.full` calls `p.Close()`): row 1 failed at
  `marks_ends_full_live_test.go:56` (the end never answered, since Close halts the ends step), but Close leaves the run
  loop copying (`awaitMailboxCopies` at `:42` passed), and the header's one command ran both tests in one binary, so
  TestAFullMarksBucketStopsNoPartition failed only for the deadline row 1 used up (`:71`, 15.26s). Re-cut: the marks
  loop's lock is held from the refusal until the partition halts, so its goroutine stops at its next hand-off
  (`serveMarks`) and copies nothing more; the header now runs each test alone.
- `mm-vmail-stop-on-end-refusal` (re-cut) → row 1 alone: `marks_ends_full_live_test.go:42: testwait:
  TestARefusedEndWriteIsRetriedInTheBackground/the_owner_that_refused_it: gave up waiting for the copies in
  ses_end_refused_other_0/...'s mailbox to number 1 30s before the test binary's deadline; last read: []`; alone:
  `marks_ends_full_live_test.go:82: testwait: TestAFullMarksBucketStopsNoPartition: gave up waiting for the copies in
  ses_full_end_other_0/...'s mailbox to number 1 ...; last read: []`. Each binary then ends in `panic: test timed out
  after 2m0s` (`FAIL ... 120.5s`): the stopped partition's run never ends, so the rig's cleanup waits out the binary.

### Fourth worker: checks (shared tree)
- `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/... ./internal/bus/`:
  no output, exit 0.
- `gofmt -l packages/envoy/internal/bus/subject_guard_test.go packages/envoy/internal/bus/subject_guard.go`: no output.
- `git apply --check` over `controls/` (before the stop control's re-cut): 849 patches, 1 fails, not mine:
  `mm-vcopy-undecodable-answered` (`patch failed: packages/envoy/internal/fanout/scan/marks_apply.go:275`; that file
  was edited at 03:26 today, adding `l.holdUndecodable(ctx, s, sid)` where the patch's context line stands; the
  control is mm-restore's, per report-mm-restore.md and report-mm-restore-c.md). Each of this turn's nine patches
  applies (checked again after the last re-cut).
- Item 5 (the by-name run of every mm-ends test in the shared tree): running, `mmendsD.PZ8B/shared-run.sh`, results in
  `mmendsD.PZ8B/shared-run.log` (each test's full output in `runs/<n>.log`).
- Item 5, first part (shared tree, `-tags natslive -parallel 1 -count=1`, before Main's `-p 2` rule; log
  `mmendsD.PZ8B/shared-run-1.log`): TestAnEndKeyAppliesAfterAnyStop PASS 15.55s; TestAnEndBDeletesNoCopy PASS 19.31s;
  TestAnOwnerEndKeyAppliesOnlyWhereItsHeadersPass PASS 20.54s; TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass PASS 45.00s
  (two rows); TestTheEndReaderReadsAgainAtEachReset (scan) PASS 16.18s; TestEveryAnswerEchoesItsRequest PASS 19.19s;
  TestAnEndOfAPendingSessionWaitsForTheWrite PASS (rows; package 43.41s); TestAWrittenBackPendingViewTakesAnEndOfItsN
  PASS 17.57s. TestAReplayedEndChangesNothing and TestAReplayedEndRetiresOnlyItsSnapshot did not build at that moment
  (`internal/fanout/scan/marks_zero_buckets_live_test.go:123:3: undefined: fanouttest`, MmZero's file mid-edit); re-run
  below. The run was stopped at Main's memory rule and resumed with `-p 2` from TestAnOlderEndBBesideATake….
- MmRestoreE reports MmRestoreC's CR72 row `TestTheEndKeyKeepCountsFromTheAnswer/envoy_fanout_restored_without_the_later_answered_key`
  failing twice in the shared tree (`marks_removals_live_test.go:109: gave up waiting for the end key answered again;
  last read: 1`; log `mmrestoreE.M7S1/run-cr72f.log`). Not investigated by running: from the log, B holds the session's
  mark source under the change of envoy_fanout (restored copy standing N 1, older than the record A ended), and
  `applyKeyed` waits (`endWait`) while `MarkPending` is `ReconcileUnsettled`; the "at=1 last=0" reader line falls at
  the test's give-up, so it does not show the end key deleted. Asked MmRestoreE to check whether B's reconcile settles
  that session. No production change of mine is involved.
- Resolved by MmRestoreE (no ends defect): B settles the session and answers the end again, under the same
  `marks.EndAnswerID`, so the lane's duplicate window keeps one message and the row's count of lane messages could not
  rise. MmRestoreE changed only that row (`endKeyAnsweredAgainAfterARestore`): it now waits for the answered key
  written anew after the restart and counts the keep from its answered_at.
- Item 5, resumed with `-p 2` (log `mmendsD.PZ8B/shared-run.log`): TestAReplayedEndChangesNothing PASS 12.46s;
  TestAReplayedEndRetiresOnlyItsSnapshot PASS 11.89s; TestAnOlderEndBBesideATakeLeavesTheRecordStanding PASS (rows
  8.99s, 8.19s); TestARefusedEndWriteIsRetriedInTheBackground PASS (rows 13.21s, 15.81s); TestAFullMarksBucketStopsNoPartition
  PASS 10.15s; TestAnUnsettledEndHoldsNoOtherSessionsEnd PASS 17.98s; TestAnEntryGoesWithItsEndKey PASS 15.51s;
  TestAnEndCWhenTheSessionRetiresItsContexts PASS (rows 10.14s, 15.80s); TestEndCIsDerivedAgainAtStartAndTakeover PASS
  13.59s; TestNoEndCFromACollectedOrUndecodableHead PASS 13.79s; TestEndCIsCheckedAtEachAcceptedHead PASS (rows 22.72s,
  15.31s, 15.92s, 14.88s, 6.53s); TestALossMarkSessionsOwnRetirementEndsItsMarkByC PASS 14.37s;
  TestACOrMRecordGoesAStreamsAgeAfterItsEnd PASS 12.90s.
- TestTheEndKeyKeepCountsFromTheAnswer: mm-ends' row "an end key answered late" PASS 20.33s; mm-restore's CR72 row
  "envoy_fanout restored without the later answered key" (MmRestoreC's) FAILED in the shared tree:
  `marks_removals_live_test.go:109: testwait: .../envoy_fanout_restored_without_the_later_answered_key: gave up waiting
  for the end key answered again 30s before the test binary's deadline; last read: 1` (553.92s). Its log's last line,
  a minute after fanout-b recorded its gate: `envoy_session_ends no longer holds the end reader's place; it reads every
  end key again identity=b952… was=b952… at=1 last=0`. Not diagnosed here (mm-restore's row; no production change of
  mine); re-run once below.
- More of item 5: TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey PASS (rows 16.83s, 17.38s, 17.53s, mm-restore's
  "an answered end key a restore brought back" 23.70s); TestAPendingRetakeStopsTheEndedRecordsDelete PASS 21.21s;
  TestATombstoneGoesAfter96Hours PASS (row 1 26.81s — over 25 s, measured under the load below; MmEndsB measured 19.33s
  for its mm-ends part in a quieter pod; row 2 9.91s); TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge PASS 292.48s:
  rows 15.60s, 34.30s, 28.07s, 38.62s, 40.11s, 26.39s, 28.71s, 44.70s, 35.97s (mm-ends' four rows were 11.93s, 13.03s,
  14.94s, 21.43s when MmEndsC measured them); TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry PASS (rows
  22.39s, 22.89s; 10.61s and 7.42s when first measured).
- The load: during this run at least three other workers' `go test` processes ran scan tests beside mine (seen with
  `pgrep -af 'go test'`), and Main reported the pod at 12 of 16 GiB. The rows' waits are real-time keeps and walks, so
  their measured times here run two to three times their earlier measures; I changed no test for these times. Rows
  measured over 25 s in this run are listed as such; a quieter re-measure is the caller's call.
- TestTheOwnerCheckReadsEachContextsAuthority's end rows PASS (25.51s — over 25 s under the load — and 22.00s).

### Fourth worker: files changed
- `packages/envoy/internal/bus/subject_guard_test.go`: `TestAGuardedCreateWithNoDeadlineGivesUpAfterRequestTimeout`
  and its fake `silentRequests`. No production file changed.
- `controls/` new: `mm-vowner-op-delete-unread`, `mm-vowner-op-direct-get`, `mm-vowner-op-withheld-kept`,
  `mm-vowner-op-forget-on-restart`, `mm-ends-delete-without-reread`, `mm-vmail-stop-on-end-refusal`,
  `mm-vmail-takeover-waits`. `mm-vowner-op-request-info` (MmEndsC's) and `mm-vmail-drop-refused-end` were proven,
  not changed.

### Fourth worker: stopped at the request budget — still to do
1. Item 5's last runs were still going when I stopped (`mmendsD.PZ8B/shared-run.sh`, job running; results land in
   `mmendsD.PZ8B/shared-run.log`): run 121 (the absence-check row "a release a new end removes"), then store
   TestTheEndReaderReadsAgainAtEachReset, TestTheEndReaderReadsOnlyEndKeys, TestEveryMarkListingPages.
2. Re-run mm-restore's CR72 row of TestTheEndKeyKeepCountsFromTheAnswer once, to see whether its failure stays; it is
   mm-restore's to diagnose.
3. `mm-vcopy-undecodable-answered` (mm-restore's) no longer applies after today's 03:26 edit of `scan/marks_apply.go`;
   its owner must re-cut it.
4. Re-measure, in a quieter pod, the rows over 25 s in this run (listed above).
- Item 5, last runs (finished after the stop above): absence-check row "a release a new end removes" PASS 26.89s (over
  25 s under the load; 15.89s when first measured); store TestTheEndReaderReadsAgainAtEachReset PASS 124.38s, rows 27.10s,
  28.19s, 21.30s, 17.11s, 15.33s, 14.78s (first two over 25 s under the load; 6.23s and 9.96s when first measured);
  store TestTheEndReaderReadsOnlyEndKeys PASS 9.82s; store TestEveryMarkListingPages PASS 17.33s (answered row 0.09s).
  Item 5 is complete: every mm-ends test and row passes in the shared tree except mm-restore's CR72 row above. Still to do
  is now items 2-4 of the list above.
