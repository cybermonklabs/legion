# Report: block mm-restore, the partition's reconcile half (MmRestore) — PARTIAL (stopped; see "Where to resume")

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel.
Scratch: `/legion/scratch/tmp/impl9512/mmrestore.OD9n` (`ctl.sh`: `sync`/`save`/`make`/`prove`/`run` on a
copy of packages/envoy under `repo/`, `GOWORK=off`; header files `h-<name>.txt`; logs `prove-<name>.log`).
Controls are proven in that copy only.

## Interface with MmZero (agreed by message)
- `reconcileSettled{Changed, Before, After, Generation, Restored, SettledAt}` in `scan/marks_restore.go`;
  `func (p *Partition) restoreWake(ctx, reconcileSettled) error` in MmZero's `marks_zero.go`, called by every
  partition's reconcile under a change, after its last forward write and held creates, before `RecordGate`
  (on a never-on stack too, where no gate is recorded).
- I read `marks-identity`, `fanout-identity`, `reconcile-gen`, `marks-reconciled`; MmZero writes them.
- The holds series: `ReconcileHold{Step, Key}`, `holdReconcilePut`, `holdFence`, `reconcileHold`,
  `reconcileHoldsLocked` and `heldCountLocked` are in `marks_restore.go`; MmZero adds `holdPlantedKey` and the
  MarkStats fields.

## Files changed
- Fourth turn (MmZero's defect report): the adapter's identity is Marks, Ends and ReconcileGen, and it refuses
  every write once its minute re-read differs from what it opened with, but the reconcile opened a new adapter only
  when envoy_session_marks' identity moved. So after a new envoy_session_ends alone (or a raised reconcile-gen)
  every write was refused until the partition restarted (seen in the test log:
  `a mark's copy write failed ... opened under {... Ends:dd65...} now {... Ends:7558...}`). Fix:
  `store/marks.go` `Opened() MarksIdentity`; `scan/marks_loop.go` `MarkStore.Opened`; `scan/marks_restore.go`
  drops the store, with no gate, when `s.Identity() != s.Opened()` (a moved marks identity still drops it gated);
  `reconcileRun.opened` removed. Test `TestANewAdapterOpensAfterAnEndsOnlyNewIdentity`
  (`marks_restore_identity_live_test.go`, AheadClock moved two minutes so the adapter re-reads): PASS 14.74 s in
  the shared tree. Control `mm-restore-adapter-kept-after-ends` (the new drop removed). Departure: the block names
  no test for this; the test name is mine.
- Note: the shared tree now holds marks_restore_{crash,deleted,endedcreate,fence,full,gate,heldendc,pending,
  refused,rule1,storedend,survives,writeback}_live_test.go, which I did not write; another worker is taking tests
  from my "Where to resume" list. I did not touch them.
- Control `mm-restore-adapter-kept-after-ends` proven (copy) →
  `marks_restore_identity_live_test.go:78: testwait: TestANewAdapterOpensAfterAnEndsOnlyNewIdentity: gave up waiting for fan-out's answer to a mark of ses_ends_renewed_0 at N 2 ...`;
  all 21 patches of mine pass `git apply --check`, none applied; `gofmt -l` clean; `go vet -tags natslive
  ./internal/fanout/scan/ ./internal/fanout/store/` clean.
- Shared-tree re-run after the fix (one process): `ok ... scan 257.050s`; TestAnUnreadableSessionKeyHoldsOnlyItsSession
  20.96 s; TestARepairLosesNoAppliedMark (now with two rows another worker added) 89.05 s; TestAPlainRestartGatesNothing
  106.30 s; TestANewAdapterOpensAfterAnEndsOnlyNewIdentity 14.16 s; MmZero's TestAnEndsOnlyNewIdentityGatesNothing
  both rows pass (13.4 / 13.1 s). Under this run's pod load three rows went over 25 s that were under it before:
  TestARepairLosesNoAppliedMark/the_empty_path 39.99 s (was 12.74), /from_a_backup_before_the_ends 25.00 s (was
  19.92), TestAPlainRestartGatesNothing/a_listed_record_and_copy_that_do_not_decode 26.81 s (was 12.85).
- `scan/marks_restore.go` (new): the reconcile goroutine (`startReconcile`, `runReconcile`, `reconcilePass`),
  identity reads and the change word, the gate (`gateHeld`), the listing flag and unsettled set behind
  `MarkPending`, the fence (`PutFence`, listings at or past F, `ReadRecordsUpTo`), `marks.Reconcile` acts in
  order (deletes first, forward writes with Decision 2's put, end (c) through `applyEnd`, copies by
  compare-and-set, write-back views with SetPending), the restored flag, held sessions (`markheld.<sid>`,
  `held.<sid>`, union on a further change, settle by the stored change, held delete then markheld purge,
  end (c) again), the minute `held.*` sweep, the gate record, the view refill at the gate's opening, the
  write-back pending log line, the holds series.
- `scan/marks_loop.go` (lines added only): `MarkStore` gains `ListMarks`, `ListOwn`, `PutFence`,
  `ReadRecordsUpTo`, `CreateHeld`, `DeleteHeld`, `DeleteRecordAt`; `Held{Full}`; `MarksOn` answers Held while
  the reconcile's gate is shut; `viewChange.restore`; `marksLoop.restore`, `reconcileHolds`; `MarkPending`
  answers `ReconcileUnsettled`; `serveMarks` serves restore changes; `readViews` loads a copy holding
  `pending` as `PendingWrittenBack` (`copyView`) and leaves an unreadable or undecodable copy to the reconcile.
- `scan/owed.go`: `MarksHooks.BeforeMarkcopyListing`, `BeforeReconcileSession`, `ReconcileSettled`,
  `BeforeCreateMarkheld`, `BeforeCreateHeld`.
- `scan/partition.go`: `Activate` starts the reconcile once the owner is set, before `HoldDamaged`.
- `scan/marks_apply.go`: under `Held{Full: true}` a mark is answered `refused: full`; a mark of a session held
  in `markheld.<sid>` waits.
- `scan/marks_absence.go`: an absence retirement waits while the gate is shut or its session is held.
- `store/marks.go`: `DeleteRecordAt`.
- `scan/marks_rig_live_test.go`: the marks world also plants both identity records, `reconcile-gen` and
  `marks-reconciled` (a plain start), via `plantReconciled` in my new `marks_restore_rig_live_test.go`.
- New test files: `scan/marks_restore_live_test.go`, `marks_restore_plain_live_test.go`,
  `marks_restore_repair_live_test.go`, `marks_restore_identity_live_test.go`,
  `marks_restore_undecodable_live_test.go`, `marks_restore_held_live_test.go`, `marks_restore_rig_live_test.go`
  (helpers: plantReconciled, putCopy, putMarkRecord, deleteKey, marksKey, putHeld, repairMarks, restoreWakeAt,
  activateVia, unreadableStore).
- `scan/marks_removals_live_test.go` (MmEnds' test, at its agreement): the CR9 row of TestATombstoneGoesAfter96Hours.
- `controls/`: the 20 patches listed under Controls.

## Tests
| Test | Red | Pass (time) |
| --- | --- | --- |
| TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart | through mm-vcopy-copy-forward-at-restart (below) | PASS 9.7 s (package run) |
| TestAPlainRestartGatesNothing (rows: takeover with no new identity; markcopy listing held; listed session held before its read; views hand-off held; copy of this activation's term) | through its controls (below) | PASS 47.5 s in all, rows 15.2 / 9.8 / 9.8 / 5.4 / 7.3 s (copy) |
| TestARepairLosesNoAppliedMark (rows: CR7 from a backup before the ends; CR17 the empty path with the restore wake before marks-reconciled) | through its controls (below) | PASS 21.8 s, rows 10.8 / 11.0 s (copy, with MmZero's partition 0 doing the generation, gate count and identity writes) |
| TestAPlainRestartGatesNothing, row **"a listed copy whose read fails"** (the architect's plain-start decision): `NoMessageAnswers` on the copy's gets; no markheld/held written, the end waits, `MarkStats().ReconcileHeld` holds `{reconcile_put, ""}`, and once the read answers the end applies and the hold clears | through mm-restore-plain-held-empty-change and mm-restore-plain-end-while-unread | PASS 15.3 s, shared tree |
| TestADeposedOwnersLateCreateIsCopied (the leader re-read of a written-back pending view) | one-off mutation in the copy (no `rereadPending`): `marks_restore_live_test.go:130: testwait: ... gave up waiting for the copy to be written from the late create's record ...; last read: {Record:<nil> ... Pending:0x... Version:1 ...}` | PASS 11.6 s (copy) |
| TestATombstoneGoesAfter96Hours (MmEnds' test; I added the CR9 row: a tombstone holding pending past its keep becomes the pending-only key, the view stays pending) | through mm-vcopy-cr09-purge-pending-tombstone | PASS 18.4 s (copy) |
| TestAMissingIdentityRecordCountsAsAChange (rows: both missing; fanout-identity alone; marks-identity alone: the copy written, the record kept) (CR18) | through mm-vcopy-cr18-missing-deletes | PASS 13.5 s, rows 4.3 / 4.1 / 5.1 s (copy) |
| TestAnUndecodableKeyAppliesNothing (rows: an undecodable copy beside its record → copy from the record; an undecodable copy with no record → held in memory, end waits; an undecodable record beside its copy under a new identity → markheld (both) and held, counted held, record never rewritten; an undecodable record while the marks-on object reads absent → planted, no markheld/held, not held) | through its controls | PASS 22.5 s, rows 4.3 / 7.8 / 5.2 / 5.2 s (copy) |
| TestAPlainRestartGatesNothing, row **"a listed record and copy that do not decode"** (the architect's decision 576873f1: markheld under `none` and held.<sid>, end waits, held count 1; after a repair restores an older readable record, markheld becomes `marks` (union), held.<sid> created again, the copy left undecodable, the session still held) | through mm-restore-plain-undecodable-in-memory and mm-restore-plain-undecodable-no-held | PASS 14.6 s, shared tree |
| TestAnUnreadableSessionKeyHoldsOnlyItsSession (CR20: envoy_fanout restored alone under a new identity, A's copy and B's record unreadable through a MarkStore wrapper) | through mm-vcopy-cr20-settle-by-identities and mm-vcopy-cr20-no-gate-while-held | PASS 12.2 s, shared tree |
| TestEveryHeldMarkerIsSettledOrSwept (CR22 a restored held key; CR23 a deposed owner's late held key) | through mm-vcopy-cr22-no-held-listing and mm-vcopy-cr23-no-sweep | PASS 9.9 s, rows 4.3 / 5.5 s, shared tree |

Shared-tree runs: TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart PASS in the shared tree; the others ran in the
copy because MmZero's and MmEnds' in-progress files broke the shared build at those moments (last seen:
`scan/marks_removals_live_test.go:109: expected declaration`, MmEnds'). Existing tests re-run after my edits, shared
tree: TestAWrittenBackPendingViewTakesItsStoredEnd, TestTheMarkStepCallsSetPendingAndEndPending,
TestAnEndKeyAppliesAfterAnyStop → `ok ... scan 33.4s`.

## Controls
| Control | Test | Failing line |
| --- | --- | --- |
| mm-vcopy-copy-forward-at-restart (new; marks/reconcile.go writes a plain start's newer copy forward) | TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart | `marks_restore_live_test.go:67: testwait: ... gave up waiting for the written-back view of ses_back_create_0 to stand pending ...; last read: {Mark:{... N:0 ...} Revision:0}` (90.6 s, its wait runs to the binary's deadline) |
| mm-vcopy-end-before-settle (unsettledLocked answers false) | TestAPlainRestartGatesNothing | `marks_restore_plain_live_test.go:146: before the listing returns MarkPending(ses_plain_listed_0) answers marks.NotPending, want ReconcileUnsettled`; `:151: before the listing returns: fan-out answered the end key end.theorem-session.ses_plain_listed_0 with {... Ended:...}, want no answer`; `:185: while the listed session is unsettled: fan-out answered ...`; `:227` |
| mm-vmail-setpending-off-loop (SetPending from the reconcile's goroutine) | TestAPlainRestartGatesNothing, hand-off row | `marks_restore_plain_live_test.go:224: while the hand-off is held the pending seam took [{Sid:ses_plain_handoff_0 Pos:{... Seq:3} End:false}], want no call` |
| mm-vcopy-writeback-own-term (no own-term skip in marks.Reconcile) | TestAPlainRestartGatesNothing, own-term row | `marks_restore_plain_live_test.go:275: with the raise's record write held the copy is {Record:... Pending:0x... ...} (found true), want the raise of N 2 left as this activation wrote it` |
| mm-vcopy-cr07-kind-lost (Derived; forward write drops the end) | TestARepairLosesNoAppliedMark | `marks_restore_repair_live_test.go:56: after the repair ses_repair_b_0 reads {... Ended:<nil> ...}, want ended (b) at N 1` (and c, op; `:82` the empty path) |
| mm-vcopy-cr17-empty-no-forward (Derived; no forward write) | TestARepairLosesNoAppliedMark | `marks_restore_repair_live_test.go:49: after the repair the mark applied after the backup reads {...} (found false), want it standing at N 1`; `:79`, `:82` |
| mm-vcopy-cr17-empty-no-wake (Derived; patches MmZero's marks_zero.go restoreWake, re-cut if MmZero moves those lines) | TestARepairLosesNoAppliedMark, empty path | `marks_restore_repair_live_test.go:88: the owner's lane holds no restore wake naming envoy_session_marks' new identity 9af6...` |
| mm-restore-plain-held-empty-change (writes markheld.<sid>, raw, with an empty change, and held.<sid> at a plain start) | TestAPlainRestartGatesNothing, "a listed copy whose read fails" | `marks_restore_plain_live_test.go:213: at a plain start the reconcile wrote markheld.ses_plain_unread_0, want the session held in memory alone`; `:216: ... wrote held.ses_plain_unread_0 ...` (8.7 s) |
| mm-restore-plain-end-while-unread (counts the unread session settled) | TestAPlainRestartGatesNothing, same row | `marks_restore_plain_live_test.go:208: while its copy cannot be read MarkPending answers marks.NotPending, want ReconcileUnsettled` (the end itself still does not apply under the control, since the ends step cannot read the copy either; the first failing line is the hold) |
| mm-vcopy-cr09-purge-pending-tombstone (MmEnds' sweepTombstones purges a tombstone holding pending) | TestATombstoneGoesAfter96Hours, CR9 row | `marks_removals_live_test.go:195: testwait: ... gave up waiting for the tombstone holding pending replaced, at its keep, by the key holding pending alone ...; last read: {Record:<nil> Tombstone:<nil> ... Pending:<nil> ...}` (the key purged) |
| mm-vcopy-cr18-missing-deletes (a missing fanout-identity read as a change of envoy_session_marks) | TestAMissingIdentityRecordCountsAsAChange | `marks_restore_identity_live_test.go:42: testwait: .../both_identity_records_missing: gave up waiting for the record's copy to be written ...; last read: {Record:<nil> ...}` (the record was deleted; the later rows then fail only on the binary's deadline) |
| mm-vcopy-undecodable-copy-absent (an undecodable copy read as no copy) | TestAnUndecodableKeyAppliesNothing | `marks_restore_undecodable_live_test.go:56: while its copy does not decode MarkPending answers marks.NotPending, want ReconcileUnsettled` |
| mm-vcopy-undecodable-record-absent (an undecodable record read as no record) | TestAnUndecodableKeyAppliesNothing | `marks_restore_undecodable_live_test.go:73: testwait: .../an_undecodable_record_beside_its_copy_under_a_new_identity: gave up waiting for the session held in markheld.<sid> ...` |
| mm-vcopy-record-alone-from-copy (an undecodable record rewritten from its copy) | TestAnUndecodableKeyAppliesNothing | `marks_restore_undecodable_live_test.go:73: ... gave up waiting for the session held in markheld.<sid> ...` |
| mm-restore-plain-undecodable-in-memory (an undecodable record at a plain start held in memory alone) | TestAPlainRestartGatesNothing, "a listed record and copy that do not decode" | `marks_restore_plain_live_test.go:253: testwait: ... gave up waiting for markheld.ses_plain_undecodable_0 under the change none ...` |
| mm-restore-plain-undecodable-no-held (no held.<sid> beside markheld.<sid>) | same row | `marks_restore_plain_live_test.go:253: testwait: ... gave up waiting for held.ses_plain_undecodable_0 ...; last read: false` |

Those patches pass `git apply --check` on the shared tree; none is left applied. `gofmt -l` on my files: no
output. `go vet -tags natslive ./internal/fanout/scan/ ./internal/fanout/store/` was clean in the shared tree when it
built (and in the copy).

## Departures and readings
- Plain-start hold (the architect's decision, dispatch://INFRA-9512/comment/707f5348-d31d-4ae8-9cb5-9737cbec8a53,
  relayed by Main): at a plain start or takeover a listed key that cannot be read holds its session in memory
  only, no markheld.<sid>, no held.<sid>; its ends wait, and the failing read holds the reconcile_put step. The
  series: spec v19 component 7 names "the reconcile's holds, by identity key and by partition and step, the steps
  being `reconcile_put`, ..."; its held-session count is "those that `markheld.<sid>` records and those whose view a
  reconcile's write-back left pending or that a later start or takeover set again from `pending`", which does not
  name a listed, unsettled session; the block's "Series values" give `reconcile_put` as "a refused forward write,
  and a listing or read of the reconcile that fails". So the row reads `MarkStats().ReconcileHeld` for
  `{reconcile_put, ""}`.
- An undecodable record at a plain start: spec v19 component 4 says "where the record does not decode, whether or
  not its copy does and whichever store's identity changed, at a start, a takeover, a reconcile or a decision of a
  mark or an end: while the stack's marks-on object reads absent such a record is planted ...; otherwise it holds
  the session, ... in `markheld.<sid>` and `held.<sid>`", and the block's "Keys that do not decode" says the same.
  But INFRA-9901's codec (`native.DecodeMarkHeld`, listenerwire/native/marks.go:1167-1170) refuses a markheld value
  whose change word disagrees with its before/after identities ("the identities disagree with the change"), and at
  a plain start the identities are equal, so no markheld.<sid> can be written there (seen: the first cut of
  mm-restore-plain-held-empty-change failed to write it with exactly that error). Raised with Main; the architect
  chose option (b) (dispatch://INFRA-9512/comment/576873f1-ba24-455b-802b-a0ac1a949d95): an undecodable mark.<sid>
  at a plain start or takeover is held in markheld.<sid> under a new change word `none` (equal identities) and in
  held.<sid>. INFRA-9901's `native.MarkHeldChangeNone` is in the tree (Main's cherry-pick). Built: `holdSession`
  writes `none` with before = after = the current identities; a `none` session settles by the plain-start rules
  (`marks.Reconcile` with Changed ""); under a further new identity `marks.UnionHeldChange` gives that change.
  An undecodable copy, and an unreadable key, at a plain start stay in memory (decision 707f5348).
- Under a change of envoy_session_marks, a copy that does not decode beside a record that does holds the
  session: the restored record may be older than the copy, so nothing is written from it (the architect's
  decision's repair row). Elsewhere such a copy is written from its record.
- A markheld written under a change whose store's record names the current identity (a missing marks-identity
  alone counts both stores changed) names that store's earlier identity "" so the codec's rule holds.
- Planted keys: the reconcile takes mark-family keys as its own only where MmZero's `markFamily` answers
  familyOwn; familyPlanted settles every listed session with no act and holds none (an undecodable record among
  them is partition 0's planted_key); familyUnknown settles none.
- The wakes' re-store: while the gate is shut, the re-wakes and lapse wakes a check of absence decides are not
  stored (`marks_absence.go`, `wakesHeld`); the next interval's are.
- `mm-vcopy-end-before-settle`, `mm-vmail-setpending-off-loop`, `mm-vcopy-writeback-own-term`, `mm-vcopy-copy-forward-at-restart`:
  the block names them without a patch text; each patch is my reading of its one-line description.
- MmEnds changed `applyKeyed`/`applyEndC` (its file) at my request to take `MarkPending`, so the reconcile's
  unsettled hold reaches the ends.

## Third turn (Main's list)
- TestAnUnreadableSessionKeyHoldsOnlyItsSession: the setup now restores envoy_fanout for real (SnapshotBucket, then
  RestoreBucket under a new identity, before the partition starts), so marks-reconciled names the old envoy_fanout
  identity and partition 0 raises the generation. PASS 7.2 s (copy, while MmEnds' marks_endc_live_test.go broke the
  shared build: `"crypto/rand" imported and not used`).
- TestEveryHeldMarkerIsSettledOrSwept, alone: PASS 12.3 s, rows 5.2 / 7.1 s (copy).
- Controls proven this turn (copy, each applied, run, reversed):
  - mm-vcopy-cr20-settle-by-identities → `marks_restore_held_live_test.go:117: testwait: TestAnUnreadableSessionKeyHoldsOnlyItsSession: gave up waiting for the ended copy to become a tombstone ...; last read: {Record:0x... Tombstone:<nil> ...}`
  - mm-vcopy-cr20-no-gate-while-held → `marks_restore_held_live_test.go:107: testwait: ... gave up waiting for marks-reconciled to name the current identities while both sessions are held ...; last read: {MarksStreamID: FanoutStreamID:4053... Generation:1}`
  - mm-vcopy-cr22-no-held-listing → `marks_restore_held_live_test.go:163: testwait: TestEveryHeldMarkerIsSettledOrSwept/a_held_key_a_restore_brought_back: gave up waiting for the reconcile to delete held.ses_held_restored_0 ...; last read: true`
  - mm-vcopy-cr23-no-sweep → `marks_restore_held_live_test.go:191: testwait: .../a_deposed_owner's_late_held_key: gave up waiting for the minute sweep to delete held.ses_held_late_0 ...; last read: true`
  - mm-restore-plain-held-empty-change (re-cut) → `marks_restore_plain_live_test.go:213: at a plain start the reconcile wrote markheld.ses_plain_unread_0, want the session held in memory alone`; `:216` held
  - mm-restore-plain-end-while-unread (re-cut) → `marks_restore_plain_live_test.go:208: while its copy cannot be read MarkPending answers marks.NotPending, want ReconcileUnsettled`
- mm-vcopy-cr17-empty-no-wake no longer applied (MmZero changed marks_zero.go:362 to
  `if marksChanged && !l.flagStandsIn(s, w) {`); re-cut against the current file and proven again →
  `marks_restore_repair_live_test.go:88: the owner's lane holds no restore wake naming envoy_session_marks' new identity d197...`
  (TestARepairLosesNoAppliedMark/the_empty_path, 15.3 s).

### Third turn results (shared tree, one `go test` process, `-tags natslive -parallel 1 -count=1`)
`go vet -tags natslive ./internal/fanout/scan/ ./internal/fanout/store/` clean, then every test of mine by name:
`ok github.com/sjawhar/envoy/internal/fanout/scan 189.458s`. Each top-level test and row:
TestATombstoneGoesAfter96Hours 17.30 s; TestADeposedOwnersLateCreateIsCopied 10.87 s;
TestAnUndecodableKeyAppliesNothing 24.98 s (rows 5.19 / 8.63 / 5.23 / 5.94); TestARepairLosesNoAppliedMark 32.66 s
(rows 19.92 / 12.74); TestAPlainRestartGatesNothing 62.73 s (rows 9.52 / 8.39 / 8.44 / 12.56 / 12.85 / 4.89 / 6.06);
TestAMissingIdentityRecordCountsAsAChange 12.82 s (rows 4.36 / 4.32 / 4.13);
TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart 5.99 s; TestEveryHeldMarkerIsSettledOrSwept 9.87 s (rows
4.33 / 5.53); TestAnUnreadableSessionKeyHoldsOnlyItsSession 12.17 s.
Every row is under 25 s; two top-level tests with several rows are over 25 s in total (TestAPlainRestartGatesNothing
62.7 s, TestARepairLosesNoAppliedMark 32.7 s). I read the 25-second rule per row; if it is per top-level test, those
two need splitting into separate top-level tests.
All 20 patches of mine pass `git apply --check` on the shared tree, none is applied; `gofmt -l` on my files prints
nothing.

## Where to resume
Every test, row and control of MmRestore's half not yet written or proven, in the order a fresh worker can take
them (the plain-start and pending-view paths first, then the identity-change paths, then rows in other blocks'
tests). Block text is `blocks/mm-restore.md` (plan v60) unless named.

1. TestAMarkDuringThePlainStartReconcileKeepsItsCopy, no control named: "a first mark created while the
   activation's reconcile runs keeps its copy and record, and a later repair of `envoy_session_marks` alone keeps
   the mark". Hold the reconcile at BeforeReconcileSession, apply the first mark, release, then RestoreMarks
   (repairMarks helper).
2. TestAWriteBackPendingViewCountsAsHeld: "the partition's MarkStats held count holds a session from its
   write-back until EndPending, and fan-out logs the session, owner, actor UID, binding generation and N from
   `pending` once ... a view set again from `pending` after a restart is counted and logged again". Controls
   mm-vcopy-held-count-misses-pending, mm-vcopy-setagain-not-counted, mm-vcopy-setagain-not-logged,
   mm-vcopy-log-line-no-actor, mm-vcopy-log-line-no-binding (each then TestMarksVCopy11). Code: heldCountLocked,
   noteWrittenBack (warn "marks: write-back pending").
3. TestAWriteBackPastTheBatchBoundKeepsTheSessionPending: "a mark settled at the batch bound while its record put is
   held by HoldRecordWritePastTheTimeout, then a restart: the reconcile writes the copy back and calls SetPending,
   no absence retirement follows, and the pending ends with EndPending at the owner's retry, the late put then
   refused, and in a second run at the re-read that finds the late put landed". Control
   mm-vcopy-writeback-not-pending. Code: rereadPending/settlePending exist (TestADeposedOwnersLateCreateIsCopied).
4. TestAPendingViewSurvivesARestart: its long paragraph (a create to an absent prior, a create over an older
   tombstone that at its keep becomes the pending-only key, a raise, an ended record written from `pending`, the
   deposed create landing before a second restart, a later N) and rows CR39 ("a pending-only key under a new
   identity of envoy_session_marks and then of envoy_fanout alone: nothing forward, no tombstone, the view pending
   again each time") and CR41 ("a written-back raise across two restarts set pending again"). Controls
   mm-vcopy-tombstone-no-pending, mm-vcopy-pending-needs-message, mm-vcopy-pending-in-memory,
   mm-vcopy-cr41-raise-drops-pending, then (second test) mm-vcopy-cr09-purge-pending-tombstone and the existing
   mm-vcopy-cr40-pending-again.
5. TestAStoredEndSettlesAWrittenBackPendingView: its four runs (owner's end (a) and an .op end written at revision
   0 copy first; a refused end put because the deposed create landed; a written-back retake under an .op end;
   DropRecordAnswers(sid, 2) with HoldRecordWrite) and CR44 ("a written-back raise with the deposed raise of N held
   and the owner's end (a) of N stored: a leader re-read with a backoff ... the end written at the revision read").
   Controls mm-vcopy-retake-pending-under-op, mm-vcopy-cr44-fence-create-only (Derived), and the existing
   mm-vcopy-pending-ends-only-on-replay (TestAnEndUnderAPendingView first).
6. TestAWrittenBackCreateEndedByItsOwnersEnd: its three rows (end (a) before the replay; the create refused for
   room with no prior ... fenced write refused, leader read writes the deposed record ended (a); HoldBeforeWriteBack
   after the refused write, CR43). Controls mm-vcopy-cr43-deposed-twin-applied, mm-vcopy-cr43-purge-unfenced.
7. TestACrashBetweenCopyAndRecordReplaysTheMark: "a crash after the copy, then a restart: the copy is written back to
   its prior and the view set pending, the owner's retry writes the record, the mark is answered once, and no
   restore wake is stored; after a new identity of envoy_session_marks the same copy is written forward" (CR1,
   CR15). Controls existing: mm-vcopy-cr15-writeback-after-repair (TestTheReconcileDecisionTable first).
8. TestACrashedCreateWritesItsPriorBack: "a create over an older tombstone refused, a crash and a restart: the older
   tombstone stands again, no tombstone stands for the refused create, the owner's retry is refused and a late mark
   of the older binding is ended".
9. TestARefusedRetakeKeepsAPendingEnd: "an end refused, the owner's next mark refused, a restart: the end is
   written forward", and CR4 ("the copy's version after the raise's write-back is the end write's, above the
   record's, and the restart's forward write retried until it lands"). Control mm-vcopy-cr04-end-at-record-version.
10. TestARestartWritesNoRefusedMarkForward ("TestARefusedRecordWriteAnswersFull's restart row") and the takeover row
    of TestARefusedEndWriteIsRetriedInTheBackground (mm-ends' test).
11. TestAPlainRestartGatesNothing, remaining rows: the CopyStep rows ("the partition stepped by hand with CopyStep
    ... from a checkpoint the test commits below P, the replay answering a session not_owner, and in a second row
    ended, before the reconcile reaches it: the reconcile still writes the deposed copy back with pending ... the
    released deposed create is refused") and CR42 ("a restart with no takeover and the old process's create held by
    HoldRecordWrite: an end (a) before and after the listing waits until the write-back, then lands at the revision
    read, ended (a) at N, the released create refused"); control mm-vcopy-end-before-settle (proven on the other
    rows) then fails this row too.
12. TestAStaleOwnerCannotLowerTheCopysVersion, CR2 rows (i) "the deposed copy put arriving after the takeover's
    owner-key write refused, and no record put sent" and (ii) "a second session whose deposed copy put of a create
    landed before the takeover, its record put held ... the new owner's replay and then end (a) ... the held put
    released: refused, the record ended (a) at its copy's version".
13. TestTheReconcileWaitsForItsFence: "a frozen fixture leader, testnats.Proxy answering the first reads from before
    the barrier: marks-reconciled waits for an answer at F", and CR32 ("record reads ... answered at a
    Nats-UpTo-Sequence between the restored messages and the restore's put: refused until one reaches F, and the
    restore wake only from such reads"). Controls: "a reconcile with no fence" and mm-vcopy-cr32-accept-below-f.
14. TestAFullBucketHoldsOnlyThePartitionsMarkWork: "after a restore, the bucket filled by fanouttest.PutRolesFence
    once the restore's reconcile-gen put has landed, with the fence put refused, the re-wake interval at three
    minutes or more ...: a mark is answered refused: full, an end put under the gate is not taken, copies ... are
    stored, no marked context retires for absence, the series reads 1", and CR16. Controls
    mm-vcopy-fence-retry-per-rewake, mm-vcopy-cr16-drop-refused-forward, mm-vcopy-cr16-forward-before-delete, and
    "a partition that stops copying, or retires a marked context, while its reconcile waits for room". Also test the
    held wakes' re-store here (code: wakesHeld).
15. TestTheGateOpeningReadsTheEndsAgain: "an end key put while the gate is shut, while an identity record is
    unreadable, or while its session is held by markheld.<sid>, and not taken, applies once that hold ends, through
    EndReader.ReadAgain"; the views refill row ("envoy_fanout restored alone from a backup without a standing mark's
    copy, its session absent past the absence bound: once the gate opens the view is standing again"); CR70.
    Controls mm-vcopy-no-reread-at-gate, mm-vcopy-gate-no-view-refill, mm-vcopy-cr70-answer-under-gate.
16. TestADeletedRecordDoesNotComeBackAfterARepair: CR10/CR13 ("envoy_fanout alone restored from before M5's delete
    ... recovered under a new identity without M5's tombstone, M5 staying ended") and CR19 ("a restored record with
    neither copy nor tombstone deleted with no copy written, beside a record next to a pending-only key settled by
    its N"). Control mm-vcopy-cr13-no-reconcile-on-recovery.
17. TestARepairLosesNoAppliedMark rows CR11 ("envoy_fanout alone restored from an older backup with every copy
    rewritten from its record and no record deleted ...") and CR14 (both buckets recovered); control
    mm-vstorage-no-copies ("Let fan-out keep no copy of the records: the repair loses the new mark, or brings back
    as standing a mark that (c) or the operator's end ended", Verification v17 marks-v-storage).
18. TestAnEnvoyFanoutRestoreWritesARefusedCreateBack and its CR12 row ("a refused raise restored the same way").
19. TestDecisionFourRuleOneAtReconcile: its rows (own retirement after/before the mark; end (b); absence before the
    mark; generation-0 contexts; a live generation-0 context; heads that keep Lost read raw). Control
    mm-vcopy-core-unknown-as-live (then TestMarksVCopy3).
20. TestAHeldSessionsSettlingDerivesEndCAgain: four rows (markheld session repaired; heads collected first; listed
    session held at BeforeReconcileSession; a write-back's pending view decided by the owner's retry). Controls
    mm-vlongstop-c-not-on-settle, mm-restore-c-on-markheld-settle-only.
21. TestAnUnreadableIdentityHoldsTheReconcile: CR29 ("marks-identity listed but unreadable under a change of
    envoy_session_marks: no branch, nothing deleted or written forward, read again once a minute,
    envoy_marks_reconcile_held{step="reconcile_put",key="marks-identity"} at 1, then settled once it reads"), CR30
    (past the hour, purged by partition 0), and the fanout-identity row. Controls mm-vcopy-cr29-unreadable-as-changed,
    mm-vcopy-cr29-no-series, mm-vcopy-cr30-purge-no-gen, mm-vcopy-cr30-purge-no-wake,
    mm-vcopy-purge-marks-bucket-identity.
22. TestARepairUnderAKeptConnectionShutsTheGate: "within bucketCheckEvery the new identity is read, the gate shuts
    and the reconcile runs, and a record fan-out deleted does not come back standing". Control
    mm-vcopy-identity-on-connect-only. Code: readIdentities reads both stream identities at the leader each pass.
23. TestACrashBetweenHeldDeleteAndMarkheldPurge: "a crash, and a lost answer, after held.<sid>'s delete and before
    markheld.<sid>'s purge: the restart purges markheld.<sid> once and the session counts settled".
24. TestAnUnreadableSessionKeyHoldsOnlyItsSession, CR21 rows: under a new identity of envoy_session_marks ("held.<sid>
    created before the gate, reconcile-gen at ended true and marks-reconciled written while it stands ... then
    held.<sid> deleted, then markheld.<sid> purged"); the union variants (kept unreadable through RestoreMarks from a
    snapshot lacking the record; the second and third variants); the BeforeCreateHeld row. Controls
    mm-vcopy-cr21-gate-before-held, mm-vcopy-cr21-ended-before-gates.
25. TestEveryHeldMarkerIsSettledOrSwept, remaining: CR22's "envoy_fanout started empty beside a standing held.<sid>"
    variant and CR23's second run ("the deposed owner paused at BeforeCreateMarkheld until the new owner has settled
    the session: its markheld.<sid> create refused, and no held.<sid> of that session standing a minute later").
    Control mm-vcopy-cr23-markheld-outside-batch.
26. TestAnUndecodableKeyAppliesNothing, remaining rows: "a mark.<sid> alone undecodable beside a copy that decodes,
    at a start, a takeover, a reconcile under each store's change and a decision of a mark and of an end" (the
    plain-start none row is in TestAPlainRestartGatesNothing); the CR48 wake-key row (with MmZero). Controls
    mm-vcopy-undecodable-answered, mm-vcopy-undecodable-reconciled, mm-vcopy-cr48-no-purge.
27. TestAMissingIdentityRecordCountsAsAChange, CR52 row ("the ends-identity of envoy_fanout missing beside a
    differing or missing record in envoy_session_marks: a change, the restore wake stored; beside an equal record:
    no change"; partition 0's ends rule). Control mm-vcopy-cr52-missing-ends-no-change.
28. Rows in mm-ends' tests: CR71 in TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge (controls
    mm-vcopy-cr71-walk-end-keys, -answered-left, -no-start-walk, -answers-before-start-walk) and CR72 in
    TestTheEndKeyKeepCountsFromTheAnswer (control mm-vcopy-cr72-no-reanswer).
29. Gazelle for marks_restore.go and the new test files (Main).
