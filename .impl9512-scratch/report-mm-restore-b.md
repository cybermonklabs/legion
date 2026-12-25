# Report: block mm-restore, items 1 to 12 of report-mm-restore.md's "Where to resume" (MmRestoreB) — PARTIAL (stopped at the request budget; see "Where to resume")

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj or git write, no Bazel.
Scratch: `/legion/scratch/tmp/impl9512/mmrestoreb.iFTG`. It holds `ctl.sh`, which works as the first worker's does (`sync`/`save`/`make`/
`prove`/`run` on a copy of packages/envoy under `repo/`, with `GOWORK=off`), headers `h-<name>.txt`, logs
`prove-<name>.log`, `item4.log`, `item5.log` and `item6.log`. Controls are proven in that copy only. The copy's
`marks/reconcile.go`, `marks/end.go`, `store/marks.go`, `scan/marks_ends.go` and `scan/marks_restore.go` are each at the original (every patch reversed).

## Files changed (all new; no production code changed)
- `scan/marks_restore_writeback_live_test.go`: the helpers `latePut` (a deposed owner's put at an expected revision,
  sent by the operator), `requireCallWithin`, `sameMark`, `awaitSettled`, `settledInto`, and `crashedMarks`/`crashedOne`/
  `crashedBelow`/`crashMarks` (an owner on a held clock applies marks as far as their copies, with each record put
  held past its timeout by `HoldRecordWritePastTheTimeout`, then crashes with its checkpoint past P or below it).
  Tests of items 1 and 3.
- `scan/marks_restore_pending_live_test.go`: `writeBackLogs`, `requireOneWriteBackLog`, `awaitHeld`. Test of item 2.
- `scan/marks_restore_survives_live_test.go`: `pendingAgedOutAge`, `sameTombstone`, `startOwner`, `startOwnerWith`,
  `requirePendingAlone`, `awaitAgedOut`, `requireNoSetPending`. Test of item 4.
- `scan/marks_restore_storedend_live_test.go`: `markSteps`, `steppingStore` (a MarkStore wrapper that notes the record
  reads and puts of one session), `putEndOf`, `plantDeposed`. Test of item 5.
- `scan/marks_restore_endedcreate_live_test.go`: `requireNeverApplied`. Test of item 6.
- `scan/marks_restore_crash_live_test.go`: `olderTombstone`, `requireNoRestoreWake`, `markAnswers`. Tests of items 7 and 8.
  It passes vet and gofmt, but neither test has been run yet.
- `controls/`: 14 new patches, listed below. Each passes `git apply --check` on the shared tree, and none is applied.

## Tests (shared tree, each with `-tags natslive -parallel 1 -count=1`, one `go test` at a time)
| Item | Test / row | Red | Pass (time) |
| --- | --- | --- | --- |
| 1 | TestAMarkDuringThePlainStartReconcileKeepsItsCopy | No control is named. Seen failing under the existing mm-vcopy-writeback-own-term (copy): `marks_restore_writeback_live_test.go:82: once the reconcile settled the session the copy is {Record:<nil> ... Pending:0x... Version:1 ...} (found true), want the create of N 1 left as this activation wrote it`; at `:93` the copy is pending-only after the record landed; at `:96` the repair never reconciled | PASS 11.20 s |
| 2 | TestAWriteBackPendingViewCountsAsHeld | through its five controls | PASS 11.61 s |
| 3 | TestAWriteBackPastTheBatchBoundKeepsTheSessionPending (rows: decided by the owner's retry; decided by the re-read that finds the late put) | through mm-vcopy-writeback-not-pending | PASS 27.09 s, rows 11.30 / 15.79 s |
| 4 | TestAPendingViewSurvivesARestart (rows: a create to an absent prior ended from pending after a restart, with ENVOY_NOTIFICATIONS' age at 4 s and passed before the end; a create over an older tombstone kept past the tombstone's keep (CR9); a raise set pending again across two restarts (CR41); the deposed create or a later N landed before a second restart (CR40); a key holding pending alone under a new identity of envoy_session_marks (CR39); the same under a new identity of envoy_fanout alone (CR39)) | Its controls are written but NOT yet proven (see Where to resume) | PASS. Rows 8.79 / 14.84 / 12.22 / 9.45 s (whole run 68.88 s), then the two CR39 rows after the split: 19.18 / 16.02 s |
| 5 | TestAStoredEndSettlesAWrittenBackPendingView (rows: the owner's end (a), and an .op end, of the deposed create's N after a takeover; each refused because the deposed create landed first; a written-back retake under an .op end of its N; the end's put answers dropped while the deposed create lands first; a written-back raise ended by its owner's stored end (CR44)) | Its controls are written but NOT yet proven | PASS 90.22 s, rows 17.54 / 16.93 / 15.52 / 7.44 / 7.17 / 12.01 / 13.61 s |
| 6 | TestAWrittenBackCreateEndedByItsOwnersEnd (rows: the owner's end (a) stored before the replay; a retried create refused for room whose deposed twin lands before the fenced end (CR43); the deposed owner's write-back released after the new owner applied the retry (CR43)) | Its controls are written but NOT yet proven | PASS 31.66 s, rows 8.86 / 11.82 / 10.98 s |
| 7 | TestACrashBetweenCopyAndRecordReplaysTheMark (rows: a restart (CR1); after a new identity of envoy_session_marks (CR15)) | not run | written, vet clean |
| 8 | TestACrashedCreateWritesItsPriorBack | not run | written, vet clean |

Under the pod's load a world's start took 6 to 12 s, so the rows that use one are 7 to 19 s. Each row was at most 25 s
in its last run. Item 3's first row came in once at 23.3 s; I then made its absence wait use 6 h steps, and it ran at 11.3 s.

## Controls (proven in the copy, each applied, run and reversed)
| Control | Test | Failing line |
| --- | --- | --- |
| mm-vcopy-held-count-misses-pending (new: the held count leaves out written-back pending views) | TestAWriteBackPendingViewCountsAsHeld | `marks_restore_pending_live_test.go:106: after the write-back MarkStats counts 0 held sessions, want the written-back session`; `:116` after the restart (25.9 s) |
| mm-vcopy-setagain-not-counted (new: a written-back view is counted only where this activation wrote the copy back) | TestAWriteBackPendingViewCountsAsHeld | `marks_restore_pending_live_test.go:116: after the restart MarkStats counts 0 held sessions, want the session whose view it set again from pending` (16.7 s) |
| mm-vcopy-setagain-not-logged (new) | TestAWriteBackPendingViewCountsAsHeld | `marks_restore_pending_live_test.go:114: after the restart: fan-out logged 0 write-back pending lines for ses_held_count_0, want one: []` (19.8 s) |
| mm-vcopy-log-line-no-actor (new) | TestAWriteBackPendingViewCountsAsHeld | `marks_restore_pending_live_test.go:104: after the write-back: the write-back pending line names actor "", want "actor-1": map[...]`; `:114` (16.7 s) |
| mm-vcopy-log-line-no-binding (new) | TestAWriteBackPendingViewCountsAsHeld | `marks_restore_pending_live_test.go:104: after the write-back: the write-back pending line names binding_generation "", want "1": map[...]`; `:114` (15.3 s) |
| mm-vcopy-writeback-not-pending (new: the write-back sets the view pending but makes no SetPending call) | TestAWriteBackPastTheBatchBoundKeepsTheSessionPending | `marks_restore_writeback_live_test.go:222: the write-back: the pending seam took [], want {Sid:ses_past_bound_0 Pos:{... Seq:11} End:false}`, both rows (35.1 s) |

Written but not proven (each header names its row and its exact command):
mm-vcopy-tombstone-no-pending, mm-vcopy-pending-needs-message (in `scan/marks_ends.go`, MmEndsB's file; re-cut it if
MmEndsB moves `applyEnd`'s `act.EndsPending` lines), mm-vcopy-pending-in-memory and mm-vcopy-cr41-raise-drops-pending
→ item 4; mm-vcopy-retake-pending-under-op and mm-vcopy-cr44-fence-create-only (Derived) → item 5;
mm-vcopy-cr43-deposed-twin-applied and mm-vcopy-cr43-purge-unfenced (in `store/marks.go`) → item 6.

## Decisions and readings
- Item 1 holds the reconcile at `BeforeMarkcopyListing`, not at `BeforeReconcileSession`. A first mark has no
  `markcopy.*` key before it, so only a listing made after the create's copy write lists the session, and that is the
  case the own-term skip guards.
- The "late"/"deposed" put: a crashed owner's put held past its timeout is never sent after the crash. So the test
  sends the same record bytes, at the revision that put expected, as the operator (`latePut`), as the first worker's
  TestADeposedOwnersLateCreateIsCopied does with `putMarkRecord`.
- Item 5's rows plant the deposed copy (`plantDeposed`, term `earlierTerm`) in place of crashing a real owner, to keep
  each row under 25 s. Items 3, 4 and 6's first row crash a real owner (`crashedMarks`).
- Item 5 row "the end's put answers dropped": the partition's own leader re-read of a pending view reads the same
  record, so a read cannot be attributed to the end's put path. The row asserts the put answers in order instead:
  `write Unknown, again Unknown, again refused 10071, write Stored`. That shows no read settled the put before its
  10071.
- Item 5's CR44 row checks two leader reads of the record before the end. It does not check "while wakes are stored".
- Item 4's first row ends by (a), which writes the copy from the ended record. The purge of a key that holds pending
  alone ("where the view ends with no record to copy") is not exercised there.
- Item 4's CR39 row runs as two rows, one for each store's new identity, to keep each under 25 s.
- MmEndsB agreed (by message) that I add the takeover row of TestARefusedEndWriteIsRetriedInTheBackground myself. The
  existing body goes into a named func called from row "the owner that refused it", next to a new row "a takeover",
  and the existing lines stay near where they are. Not done yet.

## Where to resume (MmRestoreB's list; block text is `blocks/mm-restore.md` unless named)
1. Prove item 4's controls in the copy, one row each:
   `./ctl.sh sync` the test files first, then `./ctl.sh prove <name> ./internal/fanout/scan/ '<row regex>' 150s` for:
   mm-vcopy-pending-needs-message → `^TestAPendingViewSurvivesARestart/a_create_to_an_absent_prior_ended_from_pending_after_a_restart$`;
   mm-vcopy-tombstone-no-pending and the existing mm-vcopy-cr09-purge-pending-tombstone → `.../a_create_over_an_older_tombstone_kept_past_the_tombstone.s_keep$`;
   mm-vcopy-pending-in-memory and mm-vcopy-cr41-raise-drops-pending → `.../a_raise_set_pending_again_across_two_restarts$`;
   the existing mm-vcopy-cr40-pending-again → `.../the_deposed_create_or_a_later_N_landed_before_a_second_restart$`.
2. Prove item 5's controls: mm-vcopy-retake-pending-under-op (retake row), mm-vcopy-cr44-fence-create-only (raise row),
   and the existing mm-vcopy-pending-ends-only-on-replay (first row).
3. Prove item 6's controls: mm-vcopy-cr43-deposed-twin-applied (second row) and mm-vcopy-cr43-purge-unfenced (third row).
4. Run items 7 and 8 (`marks_restore_crash_live_test.go`) and fix them until they pass. Then prove the existing
   mm-vcopy-cr15-writeback-after-repair on item 7's second row. Write and prove mm-vcopy-ignore-copy (the check rows map
   it to item 7: a reconcile that ignores a copy with no record), and mm-vcopy-prior-higher-version and
   mm-vcopy-prior-dropped (check rows (8) → item 8: a write-back as a higher-version tombstone, or one that drops the
   older tombstone, both in `marks/reconcile.go` writtenBack's prior case).
5. Item 9: TestARefusedRetakeKeepsAPendingEnd with CR4, and its control mm-vcopy-cr04-end-at-record-version (in
   `scan/marks_apply.go` writeBack: the ended copy re-encoded at the record's version). Plan: record N1 standing; end
   (a) put with the bucket full (the copy ended at version 2, record put refused); the owner's mark N2 refused for room
   (the copy written back as the ended copy at version 2 > 1, the CR4 check); restart with the bucket still full
   (forward write refused, `reconcile_put` held); free room; the forward write lands with the copy's term.
6. Item 10: TestARestartWritesNoRefusedMarkForward (no control is named; show it red by a one-off mutation), and the
   takeover row of TestARefusedEndWriteIsRetriedInTheBackground as MmEndsB agreed (see Decisions).
7. Item 11: TestAPlainRestartGatesNothing rows: the two CopyStep rows (the checkpoint committed below P, the replay
   answering not_owner and then ended before the reconcile reaches the session; the deposed copy written back with
   pending anyway; then WriteEndedM, or the stored end, at the revision read; the released deposed create refused) and
   CR42 (a restart with the old process's create held by HoldRecordWrite; an end (a) before and after the listing waits
   until the write-back, then lands at the revision read). Prove the existing mm-vcopy-end-before-settle on them.
8. Item 12: TestAStaleOwnerCannotLowerTheCopysVersion, CR2 rows (i) and (ii).
9. Gazelle for the six new test files (Main).

## Third worker (MmRestoreD): items 4 to 12 continued — PARTIAL (stopped at the request budget; see its "To resume")

Scratch: `/legion/scratch/tmp/impl9512/mmrestoreD.dclJ` (`ctl.sh` as the second worker's, plus `run <regex> <pkg> [timeout] [log]`;
a copy of packages/envoy under `repo/`, `GOWORK=off`; logs `prove-<name>.log`). Controls are proven in that copy only.

### Controls proven (copy: applied, run, reversed)
| Control | Test / row | Failing line |
| --- | --- | --- |
| mm-vcopy-pending-needs-message (item 4) | TestAPendingViewSurvivesARestart/a_create_to_an_absent_prior_ended_from_pending_after_a_restart | `marks_restore_survives_live_test.go:120: testwait: ... gave up waiting for fan-out's answer to the end key end.theorem-session.ses_survives_create_0 30s before the test binary's deadline; last read: {... Ended:<nil> ...}` (122.4 s, 150 s binary) |
| mm-vcopy-tombstone-no-pending (item 4) | TestAPendingViewSurvivesARestart/a_create_over_an_older_tombstone_kept_past_the_tombstone's_keep | `marks_restore_survives_live_test.go:154: after the write-back the copy is {Record:<nil> Tombstone:0x... Pending:<nil> ...} (found true), want the older tombstone holding the create of N 2 as pending` (12.5 s) |
| mm-vcopy-cr09-purge-pending-tombstone (existing; item 4 after its own test) | TestAPendingViewSurvivesARestart/a_create_over_an_older_tombstone_kept_past_the_tombstone's_keep | `marks_restore_survives_live_test.go:156: testwait: ... gave up waiting for the tombstone holding pending replaced at its keep by the key holding pending alone 30s before the test binary's deadline; last read: {Record:<nil> Tombstone:<nil> ... Pending:<nil> ...}` (63.4 s, 90 s binary) |
| mm-vcopy-pending-in-memory (item 4) | TestAPendingViewSurvivesARestart/a_raise_set_pending_again_across_two_restarts | `marks_restore_survives_live_test.go:184: start 0: the copy is {Record:0x... Pending:<nil> ...} (found true), want the record of N 1 holding the raise of N 2 as pending`; then `:179: ... gave up waiting for the written-back view of ses_survives_raise_0 to stand pending ...` (63.8 s, 90 s binary) |
| mm-vcopy-cr41-raise-drops-pending (item 4) | TestAPendingViewSurvivesARestart/a_raise_set_pending_again_across_two_restarts | `marks_restore_survives_live_test.go:179: testwait: ... gave up waiting for the written-back view of ses_survives_raise_0 to stand pending 30s before the test binary's deadline; last read: {Mark:{... N:0 ...} Revision:0}` at the second start (the first start's checks passed) (61.1 s, 90 s binary) |
| mm-vcopy-cr40-pending-again (existing; item 4 after TestTheReconcileDecisionTable) | TestAPendingViewSurvivesARestart/the_deposed_create_or_a_later_N_landed_before_a_second_restart | `marks_restore_survives_live_test.go:212: testwait: ... gave up waiting for the copy of ses_survives_landed_0 written from its record 30s before the test binary's deadline; last read: {Record:0x... Pending:0x... ...}` (65.9 s, 90 s binary) |
| mm-vcopy-retake-pending-under-op (item 5) | TestAStoredEndSettlesAWrittenBackPendingView/a_written-back_retake_under_an_operator's_.op_end_of_its_N | `marks_restore_storedend_live_test.go:209: testwait: ... gave up waiting for fan-out's answer to the end key end.theorem-session.ses_stored_end_retake_0.op 30s before the test binary's deadline; last read: {... Ended:<nil> ...}` (65.7 s, 90 s binary; line 209 is before my one-line import edit, 210 now) |
| mm-vcopy-cr44-fence-create-only (item 5, Derived) | TestAStoredEndSettlesAWrittenBackPendingView/a_written-back_raise_ended_by_its_owner's_stored_end (with the new wake clause, which passed under it) | `marks_restore_storedend_live_test.go:298: the ended record is {... N:1 ... Ended:0x... Version:2 ...}, want the written-back raise of N 2 from pending` (20.1 s) |
| mm-vcopy-pending-ends-only-on-replay (existing; item 5 after TestAnEndUnderAPendingView) | TestAStoredEndSettlesAWrittenBackPendingView/the_owner's_end_(a)_of_the_deposed_create's_N_after_a_takeover | `marks_restore_storedend_live_test.go:146: testwait: ... gave up waiting for fan-out's answer to the end key end.theorem-session.ses_stored_end_0 30s before the test binary's deadline; last read: {... Ended:<nil> ...}` (61.3 s, 90 s binary) |
| mm-vcopy-cr02-copy-outside-batch (existing, mm-store's CR2 control; item 12 row (i) red) | TestAStaleOwnerCannotLowerTheCopysVersion/the_deposed_copy_put_of_a_session_the_new_owner_has_not_written | `marks_restore_stale_live_test.go:38: within 10 s no copy batch of ses_stale_unwritten_0 reached the hold before its commit` (15.3 s): the copy goes out as a lone conditional put, so nothing ties it to the owner key |
| one-off `oneoff-cr02-create-no-cas.patch` (not a control: a create's record put sent as a plain put; item 12 row (ii) red) | TestAStaleOwnerCannotLowerTheCopysVersion/a_deposed_create's_copy_landed_before_the_takeover | `marks_restore_stale_live_test.go:102: after the deposed record put the record is {... Ended:0x... Version:2 ...} at 7 (found true), want the record ended (a) at N 1 at 5: the put refused` (9.8 s): the released deposed create landed over the ended record |
| mm-vcopy-ignore-copy (new; item 7) | TestACrashBetweenCopyAndRecordReplaysTheMark | `marks_restore_crash_live_test.go:63: testwait: .../a_restart: gave up waiting for the written-back view of ses_crash_copy_0 to stand pending 30s before the test binary's deadline; last read: {Mark:{... N:0 ...} Revision:0}` (90.8 s; the second row then ran into the deadline) |
| mm-vcopy-cr15-writeback-after-repair (existing; item 7 after TestTheReconcileDecisionTable) | TestACrashBetweenCopyAndRecordReplaysTheMark/after_a_new_identity_of_envoy_session_marks | `marks_restore_crash_live_test.go:96: testwait: ... gave up waiting for the crashed create written forward 30s before the test binary's deadline; last read: {... N:0 ...}` (61.2 s, 90 s binary) |
| mm-vcopy-prior-higher-version (new; item 8) | TestACrashedCreateWritesItsPriorBack | `marks_restore_crash_live_test.go:152: after the restart the copy is {Record:<nil> Tombstone:0x... Pending:0x... ...} (found true), want the older tombstone at its own version holding the create as pending`; `:167` after the retry (17.3 s) |
| mm-vcopy-prior-dropped (new; item 8) | TestACrashedCreateWritesItsPriorBack | `marks_restore_crash_live_test.go:152: after the restart the copy is {Record:<nil> Tombstone:<nil> ... Pending:0x... Version:5 ...} (found true), want the older tombstone ...`; `:167`; `:171: the late mark of the older binding is answered {... Refused:0x... Ended:<nil>}, want ended by the older tombstone's (a) at N 3` (15.7 s) |
| mm-vcopy-cr04-end-at-record-version (new; item 9) | TestARefusedRetakeKeepsAPendingEnd | `marks_restore_refused_restart_live_test.go:48: after the raise's write-back the copy is {Record:0x... ...} (found true), want the end at its write's version 2, above the record's 1` (13.5 s) |
| mm-vmail-keep-refused-copy (existing; item 10's restart test red) | TestARestartWritesNoRefusedMarkForward | `marks_restore_refused_restart_live_test.go:111: after the restart the refused create's copy is {... Pending:0x... Version:1 ...}, want none`; then `:114`, `:120`, `:123`, `:126` (the kept copies written back as pending, views pending, SetPending of both) (16.8 s) |
| mm-vcopy-end-before-settle (existing; item 11's four new rows) | TestAPlainRestartGatesNothing, CR42 rows "an end of the old process's held create put before / after the listing returns" and CopyStep rows "a replay stepped by hand answered not_owner / answered ended ..." | CR42 rows (both): `marks_restore_plain_live_test.go:468: after the listing returns, before the session settles: fan-out answered the end key end.theorem-session.ses_plain_held_create_0 with {... Absent:true ...}, want no answer` (16.8 s; the second row then `:470` MarkPending NotPending, `:474`, `:476`); CopyStep rows (both): `:559: at the replay MarkPending answers marks.PendingOwnPut, want ReconcileUnsettled` (21.1 s; the ended row then `:580` answered Absent, `:591`) (`prove-ebs-cr42.log`, `prove-ebs-copystep.log`) |
| mm-vcopy-cr43-deposed-twin-applied (item 6) | TestAWrittenBackCreateEndedByItsOwnersEnd/a_retried_create_refused_for_room_whose_deposed_twin_lands_before_the_fenced_end | `marks_restore_endedcreate_live_test.go:91: while the end's write is held the view is pending on {}, want the retry's create written back at revision 0` (16.6 s) |
| mm-vcopy-cr43-purge-unfenced (item 6) | TestAWrittenBackCreateEndedByItsOwnersEnd/the_deposed_owner's_write-back_released_after_the_new_owner_applied_the_retry | `marks_restore_endedcreate_live_test.go:142: after the deposed owner's write-back the copy is {...} (found false), want the applied record's copy left standing` (14.1 s). Stopped-owner check: this row's deposed owner runs on a fake clock and never stops, so its purge does leave; the control's failure (the copy purged) shows the purge reached the stream |
| one-off `oneoff-cr44-no-pending-wakes.patch` (not a control: no copy wake and no re-wake or lapse wake while the core's view is pending; item 5's wake clause red) | TestAStoredEndSettlesAWrittenBackPendingView/a_written-back_raise_ended_by_its_owner's_stored_end | `marks_restore_storedend_live_test.go:285: testwait: ... gave up waiting for a wake of ses_stored_end_raise_0 stored while its view stands pending ...; last read: []` (71.4 s, 90 s binary). Its first cut, which stopped only the copy wake, did not fail the row: the next tick's re-wake was stored instead, which the clause also counts |

### Files changed (this worker)
- `scan/marks_restore.go` (shared with MmRestoreC): settleAct keeps a session standing while its copy's end is written
  forward (see Decisions, item 10's takeover row).
- `scan/marks_restore_storedend_live_test.go`: item 5's CR44 row gains "while wakes are stored": after the two leader
  reads, a direct mail to the session, a stored wake of it awaited while its view stands pending on the written-back
  raise; doc comment; import of `marks`.
- `scan/marks_restore_crash_live_test.go`: item 8's test holds the restart's replay of the refused create
  (`MarksHooks.BeforeMarkDecision`) until the reconcile's write-back is checked, then expects the replay's answer and the
  owner's retry each refused: full (see Decisions); registration awaited before the first mark.
- `scan/marks_restore_refused_restart_live_test.go` (new): items 9 and 10, TestARefusedRetakeKeepsAPendingEnd (CR4) and
  TestARestartWritesNoRefusedMarkForward.
- `scan/marks_restore_stale_live_test.go` (new): item 12, TestAStaleOwnerCannotLowerTheCopysVersion, rows (i) and (ii).
- `scan/marks_restore_plain_live_test.go`: item 11, TestAPlainRestartGatesNothing gains the two CR42 rows and the two
  CopyStep rows, helper `stepUntil`, doc comment.
- `scan/marks_ends_full_live_test.go` (mm-ends' file, as MmEndsB agreed; MmEndsC told): TestARefusedEndWriteIsRetriedInTheBackground's
  body is `refusedEndIsRetried(t, takeover)`, called from rows "the owner that refused it" and "a takeover".
- `controls/` (new): mm-vcopy-ignore-copy, mm-vcopy-prior-higher-version, mm-vcopy-prior-dropped (marks/reconcile.go),
  mm-vcopy-cr04-end-at-record-version (scan/marks_apply.go writeBack).

### Tests (shared tree, `-tags natslive -parallel 1 -count=1`, one go test at a time)
| Item | Test / row | Red | Pass (time) |
| --- | --- | --- | --- |
| 7 | TestACrashBetweenCopyAndRecordReplaysTheMark (a restart; after a new identity of envoy_session_marks) | through mm-vcopy-ignore-copy and mm-vcopy-cr15-writeback-after-repair | PASS 38.32 s, rows 15.76 / 22.56 s |
| 8 | TestACrashedCreateWritesItsPriorBack | first cut failed (see Decisions); through mm-vcopy-prior-higher-version and mm-vcopy-prior-dropped | PASS 7.56 s |
| 9 | TestARefusedRetakeKeepsAPendingEnd (CR4) | through mm-vcopy-cr04-end-at-record-version | PASS 12.65 s; again 8.94 s |
| 10 | TestARestartWritesNoRefusedMarkForward | through mm-vmail-keep-refused-copy | PASS 11.78 s |
| 10 | TestARefusedEndWriteIsRetriedInTheBackground (the owner that refused it; a takeover) | the takeover row failed on the current code (see Decisions) | after the fix: PASS 30.18 s, rows 14.91 / 15.27 s |
| 12 | TestAStaleOwnerCannotLowerTheCopysVersion (rows (i), (ii)) | first cut failed (deposed put never sent; see Decisions); row (i) through mm-vcopy-cr02-copy-outside-batch, row (ii) through the one-off create-no-cas | PASS 12.31 s, rows 5.91 / 6.40 s |
| 11 | TestAPlainRestartGatesNothing, CR42 rows ("... put before / after the listing returns") and CopyStep rows ("a replay stepped by hand answered not_owner / answered ended ...") | re-cut with the puts held in transit (see Decisions). `run7.log` (shared tree): CR42 rows PASS 33.11 / 40.50 s (15-17 s in the first run; over 25 s under that run's load), CopyStep not_owner PASS 113.49 s. `run8.log` (copy, shared tree broken by `scan/marks_frontier.go: l.frontier undefined`, another worker's): not_owner PASS 86.31 s; ended row FAILS `marks_restore_plain_live_test.go:567: ... gave up waiting for fan-out's answer to the end key end.theorem-session.ses_plain_stepped_0 ...` (the stored end not applied after the hand-off). Both CopyStep rows are far over 25 s: each `stepUntil` takes 25-30 s | — |
| 5 | TestAStoredEndSettlesAWrittenBackPendingView, CR44 row with the wake clause | wake clause red through the one-off cr44-no-pending-wakes (pending) | PASS 16.82 s (row alone, shared tree) |

### Decisions and readings
- Item 8: a crash while the refused create's write-back is held leaves the mark's source above the checkpoint, so the
  restart replays it. The first cut (no hold) saw the owner's retry unanswered for 75 s after the reconcile's
  write-back; I read it as the retry arriving while the replay's own put was in flight, which `stepMark` settles with no
  answer (`PendingOwnPut`). The test now holds the replay at `BeforeMarkDecision` until the reconcile's write-back is
  checked, then expects the replay answered refused: full, then the owner's retry.
- Item 10's takeover row: "a takeover meanwhile keeps the session standing" read as both the record and the new
  owner's view (Verification v17 marks-v-mail (9): "each mark stands until its end takes effect"). Seen failing on the
  current code: `marks_ends_full_live_test.go:49: after the takeover, while envoy_session_marks is full, the new owner's
  view of ses_end_refused_0 is {Record:{... N:1 ... Ended:0x... Version:2 ...}}, want standing at N 1` (row 15.28 s;
  the rest of the row passed: no answer while full, record standing, the end answered within a minute of room). The
  new owner loads its views from the copies, and the copy holds the refused end, so the session was unmarked while its
  record stood. Fix in `scan/marks_restore.go` settleAct (4 lines, before the forward write's put): where the forward
  record is ended and the record read stands, post the record's standing view first; the forward write's success posts
  the ended view as before. MmRestoreC told.
- Item 12, row (i)'s first cut (deposed owner held at `BeforeMarkDecision`, released after the takeover) never sent
  its copy put. Diagnosed in the copy with debug logs at the job's steps and a recording of every `$KV.` publish on the
  deposed owner's proxy: the deposed job decided `marks.Create` with its context live, but its owner had already
  stopped (`store: the owner of partition 0 at term 1 stopped: store: the copy fence refused a control record ...
  10071`, the takeover's copy fence), so the store refused the write locally and only an authority put and a head put
  left that connection. The prefix was not at fault. So a deposed put can arrive after the takeover only if it left
  before it: rows (i) and (ii) now hold the deposed owner's put in transit with `a.proxy.Withhold`: (i) the copy
  batch's commit message (`Nats-Batch-Commit`), released once the new owner's activation returns; (ii) the create's
  record put, released after the new owner's end (a). The waits for those holds are bounded at 10 s (the old wait ran
  240 s). No code change. Then PASS 12.31 s, rows 5.91 / 6.40 s (shared tree), with TestARefusedRetakeKeepsAPendingEnd
  PASS 8.94 s in the same run.
- Item 11 (CR42 and CopyStep rows): the same cause as item 12. The deposed or old process, held at `HoldRecordWrite`,
  is stopped by the takeover or restart before its release, so its store sends no record put, and a "released create
  refused" check passes with nothing sent. All four rows now hold that put in transit (`a.proxy.Withhold` of the record
  subject; new helper `requireHeldWithin`, a 10 s bound, also used by item 12).

- `marks_restore.go` vet and gofmt clean in the shared tree after my edit; `go vet -tags natslive ./internal/fanout/scan/`
  clean at 02:4x with all my files. Every patch I wrote passes `git apply --check` on the shared tree when written.

### To resume (MmRestoreD's list)
Scratch `ctl.sh` in `/legion/scratch/tmp/impl9512/mmrestoreD.dclJ`; its copy `repo/` was refreshed from the shared tree
(internal/fanout and listenerwire) at the stop. Prove each control with `./ctl.sh prove <name> ./internal/fanout/scan/
'<regex>' 90s`; one-off mutations (not controls, kept in the scratch dir) with `./ctl.sh proveone <name> ...`.
1. (done, see Decisions) Item 12 row (i)'s cause found; test rewritten; run it and row (ii) alone, each ≤ 25 s, and
   re-run TestARefusedRetakeKeepsAPendingEnd (passed alone at 12.65 s; its failure in `run3.log` is the binary's deadline).
2. Item 7: prove mm-vcopy-ignore-copy (whole test) and the existing mm-vcopy-cr15-writeback-after-repair
   (`^TestACrashBetweenCopyAndRecordReplaysTheMark/after_a_new_identity_of_envoy_session_marks$`).
3. Item 8: prove mm-vcopy-prior-higher-version and mm-vcopy-prior-dropped (`^TestACrashedCreateWritesItsPriorBack$`).
4. Item 9: prove mm-vcopy-cr04-end-at-record-version (`^TestARefusedRetakeKeepsAPendingEnd$`); expected first failure
   at the copy-version check after the raise (`marks_restore_refused_restart_live_test.go:48`).
5. Item 10: prove the existing mm-vmail-keep-refused-copy on `^TestARestartWritesNoRefusedMarkForward$` (the restart then
   writes the kept copies back as pending). The takeover row's red is the pre-fix failure above; one-off
   `oneoff-takeover-end-as-written.patch` (forward refused taken as written) is ready if a mutation red is wanted.
6. Item 12: red for row (i) through the existing mm-vcopy-cr02-copy-outside-batch; for row (ii) through the one-off
   `oneoff-cr02-create-no-cas.patch` (CR2's record-no-cas control touches only non-create puts, and (ii)'s deposed put is
   a create).
7. Item 5: run the CR44 row unpatched in the shared tree; red for the wake clause through the one-off
   `oneoff-cr44-no-pending-wakes.patch` (no copy wake while the view is pending).
8. Item 6: prove mm-vcopy-cr43-deposed-twin-applied (second row) and mm-vcopy-cr43-purge-unfenced (third row), as the
   second worker's list says.
9. Item 11: run the CR42 rows (`^TestAPlainRestartGatesNothing/an_end_of_the_old_process.s_held_create_put_.*$`) and the
   CopyStep rows (`^TestAPlainRestartGatesNothing/a_replay_stepped_by_hand_.*$`); fix until each passes ≤ 25 s; then
   prove the existing mm-vcopy-end-before-settle on each of the four. The CopyStep rows activate fanout-b with
   `scan.Activate` and no Run, step it with `stepUntil` (a sentinel direct mail before each CopyStep+CommitStep), hold
   the reconcile at BeforeReconcileSession, and keep the deposed owner on a fake clock so its checkpoint stays below P.
10. Gazelle for `marks_restore_refused_restart_live_test.go` and `marks_restore_stale_live_test.go` (Main).

### To resume, after the second turn (supersedes steps 1-9 above)
Done this turn: steps 1-6 (item 12 diagnosed and passing; reds proven for items 7, 8, 9, 10 and 12); item 5's row passes
unpatched; item 11's four rows re-cut. Left, in order:
1. Item 11 CopyStep rows: make each ≤ 25 s. Each `stepUntil` takes 25-30 s (CopyStep's fetch of each source between
   the deposed checkpoint and P, plus 3 s idle steps); measure where the steps go (count sources before P, time each
   CopyStep) before changing the helper. Then the "answered ended" row's stored end, never answered after the hand-off
   (`:567`, `run8.log`): find why the ends step does not decide the written-back view on a hand-stepped partition.
2. Item 11 CR42 rows: re-measure alone (33 / 40 s in a loaded run, 15-17 s before); then prove the existing
   mm-vcopy-end-before-settle on all four rows.
3. Item 5: prove the wake clause red with `./ctl.sh proveone cr44-no-pending-wakes ./internal/fanout/scan/
   '^TestAStoredEndSettlesAWrittenBackPendingView/a_written-back_raise_ended_by_its_owner.s_stored_end$' 90s`.
4. Item 6: prove mm-vcopy-cr43-deposed-twin-applied (second row) and mm-vcopy-cr43-purge-unfenced (third row). Check
   first whether item 6's third row holds its deposed owner at `HoldBeforeWriteBack` and so meets the same stopped-owner
   cause as items 11 and 12 (its "purge refused" could then pass with nothing sent).
5. Re-run in the shared tree once `scan/marks_frontier.go` builds again: TestAStaleOwnerCannotLowerTheCopysVersion and
   the item 11 rows (last shared-tree run of item 12: PASS 12.31 s).
6. Gazelle for `marks_restore_refused_restart_live_test.go` and `marks_restore_stale_live_test.go` (Main).

### Third turn: item 11 CopyStep rows, measured (copy, instrumented, then restored; log `dbg11.log`)
- Where the 25-30 s per phase goes: in the replay phase the first nine `CopyStep`s each waited the full 3 s idle bound
  with no source delivered (03:22:18 to 03:22:47), then every source came in milliseconds (copy steps 2-50 ms, commit
  steps under 61 ms). Cause: the deposed owner runs on a fake clock (to keep its checkpoint below P), so its authority
  pass never runs, it never learns the copy fence stopped it, and it never hands back the durable deliveries it holds
  (`TestAStoppedOwnerHandsBackItsDeliveries`: a stopped owner hands them back at once); the durable redelivers them only
  after `scan.AckWait`, 30 s. Planned fix, in the rows, not `stepUntil`: once the new owner's `scan.Activate` returns,
  advance the deposed owner's fake clock until `a.Err()` is set (its pass refused), so it hands its deliveries back.
  Not yet made.
- The "answered ended" row's stored end: after the hand-off set `PendingWrittenBack` (03:22:54), the ends step tried the
  end key every ~10 s and each try returned `endRetry` (outcome 1) with no log line, view still `PendingWrittenBack`.
  So it is not the hand-off: `applyKeyed` reaches `applyEnd` (it passed the pending-kind check) and ends on one of its
  silent retry branches (`endsReady` not ready, the identity check, `answeredNames`, `endHeads`, `ApplyEnd` answering
  `Wait`, `writeEnded` refused or lost for every round, or an unsettled put). Next: log the decision type and the put
  outcome in `applyEnd` in the copy to find the branch, then decide test or code.
- Clock fix made in the shared test (CopyStep rows: once the new owner's `scan.Activate` returns, `awaitWithin` moves
  the deposed owner's fake clock a minute at a time until `a.Err()` is set). Copy run `dbg12.log`: the not_owner row
  PASS 21.30 s (86 s before). The ended row still fails at `:574`, and no `applyEnd` debug line printed, so its tries end
  before `applyEnd`; with the replies of the earlier tries (`endWait` under `ReconcileUnsettled`) the remaining silent
  branch is `answeredNames` (a failed read of `answered.<owner>.<sid>`). `dbg13.log` logs that branch.
- Ended row, root cause (`dbg13.log`): every try reached `applyEnd` under `PendingWrittenBack` but printed no decision,
  so it returned at `endHeads`. `endHeads` reads the session's contexts by `sessionContexts`, which posts a heads request
  on the views hand-off and waits `headsWait` (10 s) for the partition's goroutine to serve it. The hand-stepped
  partition serves the hand-off only inside a step that decides a source, and after the written-back view the row took
  no step, so every heads request timed out and the end went back to the retry list. In a running partition every turn
  serves the hand-off, so this is the row's stepping, not a hand-off defect: no code change. The row now steps the
  partition until the stored end is answered (`stepUntil`, "the stored end's answer"). Not yet run.
- Shared tree `run9.log` after both fixes: all four item 11 rows PASS: CR42 14.72 / 12.78 s, CopyStep not_owner
  31.63 s (over 25 s), ended 18.86 s. The not_owner row spends its excess on idle copy steps (each 3 s); `stepUntil`'s
  idle bound is now 1 s (`run10.log` pending).
- `run10.log` (shared tree, idle bound 1 s): both CopyStep rows PASS but at 35.02 / 35.40 s, slower than `run9.log`'s
  31.63 / 18.86 s with the 3 s bound, so the idle bound is not what sets their time; run-to-run load swings these rows
  by 15 s or more. Not yet measured per phase in a quiet run. Next: log each phase's wall time once (world start,
  deposed owner's mark, takeover and its stop, each `stepUntil`) to find the remaining wait, then cut it; then prove
  `mm-vcopy-end-before-settle` on all four item 11 rows; then items 5 (wake one-off) and 6 (cr43 controls, checking its
  third row for the stopped-owner cause first).
- Phase timing (shared tree, temporary `t.Logf` lines, removed after): `run11.log`, not_owner / ended rows: world
  start 11.26 / 9.58 s; deposed owner up 0.9 / 0.45 s; its mark held 0.3 / 0.15 s; new owner activated 0.4 / 0.13 s;
  deposed owner stopped and reconcile held 0.16 / 0.06 s; replay answered 4.8 / 3.8 s (stepping); write-back 0.1 /
  0.03 s; view served 0.3 / 0.2 s; end 1.6 / 0.3 s; release check 1.0 / 1.0 s. Body done at 20.86 / 15.72 s; rows
  29.97 / 19.90 s in all. `run12.log` (not_owner alone): body done 16.00 s, cleanup 6.58 s (the rig's teardown), row
  22.58 s. So the row's own steps are about 5-9 s; the rest is the marks world's start (10-11 s) and teardown (5-9 s),
  shared by every marks row, which load swings (the 35 s runs were under load). No further cut is in the row's steps.

### To resume, after the third turn (supersedes the earlier lists)
Done this turn: item 11's CopyStep rows measured and their two waits removed (deposed owner's held deliveries; the ended
row's unserved heads request); all four item 11 rows pass and fail under mm-vcopy-end-before-settle; item 5's wake
clause shown red; item 6's two cr43 controls proven, its third row checked for the stopped-owner cause (not affected).
Left:
1. The CopyStep rows are 19.9-22.6 s in a quiet run but 30-35 s under load; their own steps take 5-9 s, the rest is the
   marks world's start (~10 s) and teardown (5-9 s). If the 25 s rule must hold under load, the rig's start and
   teardown are the place to cut, which is outside these rows.
2. Gazelle for `marks_restore_refused_restart_live_test.go` and `marks_restore_stale_live_test.go` (Main).
- Final shared-tree run on the merge of main (`run13.log`, vet clean first): TestARefusedEndWriteIsRetriedInTheBackground
  PASS 41.53 s (rows 17.21 / 24.32 s); TestARefusedRetakeKeepsAPendingEnd PASS 13.83 s; TestAStaleOwnerCannotLowerTheCopysVersion
  PASS 34.73 s (rows 15.71 / 19.02 s); TestARestartWritesNoRefusedMarkForward PASS 19.61 s; TestACrashedCreateWritesItsPriorBack
  PASS 12.06 s; TestACrashBetweenCopyAndRecordReplaysTheMark PASS 35.53 s (rows 18.72 / 16.81 s). Item 11's four rows
  last passed in `run9.log` (14.72 / 12.78 / 31.63 / 18.86 s) and, with the CopyStep rows' final code, `run11.log`
  (29.97 / 19.90 s); the phase-timing lines added for `run11.log` are removed.
- Pod rule from Main (after this turn): every `go vet` and `go test` with `-p 2`, one go process at a time, vet only the changed packages plus `./internal/fanout/scan/`. `ctl.sh` in the scratch dir does not pass `-p 2` yet; add it before the next use.
