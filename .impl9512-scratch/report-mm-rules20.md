# Report: two rule changes from INFRA-8633's round 5b (INFRA-9512), worker MmRules20

Status: stopped at the request budget, part-way. One pod run done: the red batch below (scratch tree, deliberate
red form of `marks_restore.go`), log `/legion/scratch/tmp/rules20.0AJp/run1-red.log`, `FAIL ... scan 9.098s`:
- `--- FAIL: TestTheReconcileChangeDecisionTable/CR75:_fanout-identity_written_under_the_current_marks_identity_beside_a_differing_marks-identity_and_fanout-identity:_envoy_fanout_alone`
  (`changed() = "both", want "fanout"`) and `.../fanout-identity_written_under_the_current_marks_identity_beside_a_differing_marks-identity,_fanout-identity_current:_no_change`
  (`changed() = "marks", want ""`): the two Q2 override rows, red as wanted. Every other row PASS, including the
  old-identity, older-release and purge-path rows, which state today's rule and stay as it is (their controls prove them).
- `--- FAIL: TestAHeldSessionsStoredChangeAgreesWithItsIdentities/CR75:_envoy_fanout_alone,...` (earlier side
  `{MARKS1 FANOUT1}`, want `{MARKS2 FANOUT1}`): red as wanted; the other four rows PASS.
- `--- PASS: TestARefusedCreateOverADeposedLiveCopyRestoresItsPrior (8.62s)` before any change: Q1 is already held.
No green run yet. Pod rule since then (Main): `podgo.sh` ends any command after 10 minutes; use it only for one named
test with `-count=1` (no `-v` suites, no soaks) or one package's vet; anything longer goes to the remote route. So
the green step runs the three scan tests one at a time, not as one `-v` batch.
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512` (shared jj tree; no jj/git write made).
Decision built to: dispatch://INFRA-8633/comment/1d565e7a-688c-48a8-b022-c1942ff69dea (`rules-8633-1d565e7a.md`).

## Decisions taken with Main
- Q2's codec is INFRA-9901's (`IdentityRecord` in `contracts/src/envoy-native-marks.ts`, Go in
  `listenerwire/native/marks.go`, vectors in `fixtures/envoy-native/marks.json`). Main chose option (B): INFRA-9901
  adds `FanoutIdentityRecord {stream_id, marks_stream_id?}` (FANOUT_IDENTITY_RECORD_MAX_BYTES 165, IdentityRecord
  unchanged at 80) in its round-1 push; Main cherry-picks it. Until then Q2's decision code reads the field through a
  local seam (`identities.marksUnder` in `scan/marks_restore.go`), which nothing fills.
- The reverse-order scratch run is dropped (Main: INFRA-8633's model ran it and found no difference; no symmetric rule).
- Q2 gets one more row (INFRA-7180's approval note): the override applies only while `marks-identity` is present.
- Main added a third rule (dispatch://INFRA-9512/comment/06f12c9b-5926-422f-a0d3-561006a1e7b4): an end that the
  reconcile's forward write lands, from a copy holding an end the record lacked, is answered on the owner's lane with
  the write path's id ((c)/(m): the ended mark's binding generation; keyed: its key's subject and sequence); a repeat
  is one (the answered key's dedupe). Row first in the reconcile's forward-write table; control
  `mm-vmail-forward-end-unanswered`; tell MmVmailE when it compiles.
- INFRA-9901's round 1 (FanoutIdentityRecord among it) is in the shared tree's history; the shared tree's fan-out
  packages do not compile until MmRecords9901 adapts them, so my pod runs use my scratch worktree
  `/legion/scratch/tmp/rules20.0AJp/tree` (snapshot 31bcd028, old API) with my files copied in.

## Q1: a create's prior over a live copy
Finding: fan-out's code already gives a create over a live copy with no record that copy's own prior. The prior
is not the core's: `scan/marks_apply.go` `readMark` maps a live create copy that holds `prior`, with no record, to
`marks.Tombstone{prior}` (since 459eea5324, the mm-apply commit), so `markWrite` gives the create that prior and
`writeBack` writes it back at a refusal; a live copy with no `prior` maps to `NoRecord`, so the create's prior is
absent, which is that copy's own. The core's `marks.Create` carries no prior, so there is no create table in the
core to put the row in; the lowest test of the create's prior is scan's refused-create natslive test.
- Row: `TestARefusedCreateOverADeposedLiveCopyRestoresItsPrior` (new file
  `scan/marks_answer_prior_live_test.go`): a deposed owner's live create copy of binding 2 holding binding 1's
  tombstone as prior, no record; the takeover's reconcile held at `BeforeReconcileSession`; envoy_session_marks
  full; the replayed create (2, 1) is refused full; the copy reads binding 1's tombstone again; room freed, the
  reconcile released, a late mark (1, 2) is answered ended (a) at N 3 and no record stands.
- Control: `controls/mm-vcopy-cr74-prior-absent-over-live-copy.patch` (removes `readMark`'s live-copy case).
- Rig case: `TestMarksVCopy15CR74` in `markcheck/marks_vcopy15c_live_test.go`.

## Q2: fanout-identity names the marks identity it was written under
- Codec: INFRA-9901's `native.FanoutIdentityRecord {StreamID, MarksStreamID}`; encoded maximum
  `FanoutIdentityRecordMaxBytes` = 165 B (vector "both identities at every bound",
  `{"stream_id":"x*64","marks_stream_id":"z*64"}`), against INFRA-7052's 256 B row; `IdentityRecordMaxBytes` stays 80.
- `scan/marks_restore.go`: `identities.fanoutUnder` (the marks identity fanout-identity names);
  `changed()`: beside a present marks-identity, envoy_session_marks counts unchanged where `fanoutUnder` names
  its current identity; a missing marks-identity is still a change of both. `readIdentities` decodes
  fanout-identity with `DecodeFanoutIdentityRecord`. `heldBefore` (holdSession's earlier side, extracted).
- Rows: `TestTheReconcileChangeDecisionTable` and `TestAHeldSessionsStoredChangeAgreesWithItsIdentities` (new file
  `scan/marks_restore_change_test.go`, package scan, no tag).
- Writer row: `TestTheGatesLastStepWritesFanoutIdentityUnderTheMarksIdentity` (new file
  `scan/marks_zero_fanoutid_live_test.go`). Writer: `marks_zero.go` `writeFanoutIdentity(ctx, fanout, marks)` writes
  `FanoutIdentityRecord{fanout, marks}` where fanout-identity does not hold both; endReconcile and settleNeverOn call it.
  Red (shared tree, the two call sites put back on `writeIdentity` for the run, then restored): `--- FAIL:
  TestTheGatesLastStepWritesFanoutIdentityUnderTheMarksIdentity (10.56s)` `marks_zero_fanoutid_live_test.go:42: after the
  reconcile fanout-identity reads {StreamID:3a87cd6a... MarksStreamID:}, want {StreamID:3a87cd6a... MarksStreamID:a084ce41...}`.
- Controls: `mm-vcopy-cr75-change-by-other-record-only.patch`, `mm-vcopy-cr75-override-without-marks-identity.patch`.
- Re-cut (headers unchanged; changed()'s lines moved): `mm-vcopy-cr13-no-reconcile-on-recovery.patch`,
  `mm-vcopy-cr18-missing-deletes.patch`; both `git apply --check` clean on the shared tree.
- Test helper: `scan/marks_zero_rig_live_test.go` `zeroWorld.identity` decodes fanout-identity with its own codec.
  VCopyC changed markcheck 15b's `crcIdentity` the same way at my request.
- Rig case: `TestMarksVCopy15CR75` in `markcheck/marks_vcopy15c_live_test.go`.

## Rule 3: an end a forward write lands is answered
- Rows (`marks/reconcile_test.go`): in `TestTheReconcileDecisionTable` three plain-start rows (an end (a), an end (c), an
  end (b) over the record's (a)), the CR11 envoy_fanout-alone row and the CR21 unread row want `Landed`; helper
  `landedBy`. New `TestAForwardWriteAnswersTheEndItLands`: for an end (c), (m), an owner's (a) and an operator's (b),
  ApplyEnd's own write over a standing record, given an earlier term as the refused copy, is written forward at a
  plain start, and `Landed.Answer` gives ApplyEnd's own answer and the write path's id inputs
  (`UnkeyedEnd{case, binding}`, `KeyedEnd{case, Place{"$KV.envoy_session_ends."+key, seq, ends identity}}`).
- Red, shared tree: `--- FAIL: TestTheReconcileDecisionTable` with exactly the five rows above failing
  (`reconcile_test.go:58: Reconcile:`), `FAIL github.com/sjawhar/envoy/internal/fanout/marks 0.099s`.
- Code: `marks/reconcile.go` `ReconcileAction.Landed`, `LandedEnd` with `Keys(sid)` and `Answer(sid, key)`, `landing`
  (set after decide wherever the forward write holds an end that `in.Record` lacks: absent, standing, or ended by
  another end) and `sameEnd`. `scan/marks_restore.go` `settleAct` calls `answerLanded` once the forward write is
  stored: a keyed end's key is the one of `Keys(sid)` that `ReadEndKeyAt` finds at its position (none: logged, the end
  reader answers it); the answer is published on the owner's lane with `marks.EndAnswerID` over the wake key, as the
  EndC path there.
- Green, shared tree: `ok github.com/sjawhar/envoy/internal/fanout/marks 0.099s` (TestTheReconcileDecisionTable) and
  `ok ... 0.020s` (TestAForwardWriteAnswersTheEndItLands), each run alone.
- Control: `controls/mm-vmail-forward-end-unanswered.patch` (Reconcile never sets Landed). Proven in my scratch tree
  (31bcd028 + the shared tree's reconcile.go/reconcile_test.go): `git apply` clean; `--- FAIL:
  TestTheReconcileDecisionTable` with the same five rows (`reconcile_test.go:58: Reconcile:`) and `--- FAIL:
  TestAForwardWriteAnswersTheEndItLands` in all four subtests (`reconcile_test.go:200: ... Landed:(*marks.LandedEnd)(nil)
  ..., want the end written forward and landed`); `git apply -R` clean. Its run on MmVmailE's (9) is in job 2.
- `go vet ./internal/fanout/scan/` clean (vet-exit=0) in that scratch tree with rule 3's scan change; MmVmailE told.
- Re-cut for reconcile.go's moved lines (headers unchanged): `mm-vcopy-cr40-pending-again.patch`,
  `mm-vcopy-writeback-own-term.patch`. Every control on `marks/reconcile.go` and `scan/marks_restore.go` passes
  `git apply --check` on the shared tree.

## Q2 heldBefore
- Fixed in the shared tree: under an envoy_fanout-alone change the earlier side names envoy_session_marks at its
  current identity. Red seen (run1 above); green on the remote route (job 1 rows, below).

## Remote
- Scratch commit 96a3ba5b72d76d2466b8e664956c423bffc55282 on 31bcd028, pushed to
  `refs/heads/scratch/INFRA-9512-rules20`: Q1/Q2 scan files (old-codec reader), the CR74-only form of
  `marks_vcopy15c_live_test.go`, the five Q1/Q2 controls and `rules20-job.sh` (vet, the three scan rows, each control
  with its failing lines, CR74 scaled, CR74 scaled under its control, CR74 record). Job launched:
  `--ref 96a3ba5b... --class build-nosandbox-spot --mem 8Gi --deadline 10800 --out /legion/scratch/tmp/rules20.0AJp/rt1.log --sh 'bash rules20-job.sh'`.
- Job 1 result (exit 0, log `/legion/scratch/tmp/rules20.0AJp/rt1.log`):
  - vet (scan, markcheck; natslive and natslive,markcheck_scaled): `vet-ok`.
  - rows: `ok github.com/sjawhar/envoy/internal/fanout/scan 3.840s` (TestTheReconcileChangeDecisionTable,
    TestAHeldSessionsStoredChangeAgreesWithItsIdentities, TestARefusedCreateOverADeposedLiveCopyRestoresItsPrior: green,
    with the heldBefore fix).
  - mm-vcopy-cr74-prior-absent-over-live-copy: `--- FAIL: TestARefusedCreateOverADeposedLiveCopyRestoresItsPrior (3.75s)`
    `marks_answer_prior_live_test.go:46: after the refusal the copy holds {...} (found false), want the deposed create's prior`.
  - mm-vcopy-cr75-change-by-other-record-only: `--- FAIL: TestTheReconcileChangeDecisionTable` (its two CR75 override
    rows: `changed() = "both", want "fanout"`; `changed() = "marks", want ""`) and `--- FAIL:
    TestAHeldSessionsStoredChangeAgreesWithItsIdentities/CR75:...` (`under "both" the earlier side is {MARKS1 FANOUT1}`).
  - mm-vcopy-cr75-override-without-marks-identity: `--- FAIL: TestTheReconcileChangeDecisionTable/marks-identity_missing,_as_on_the_purge_path,...: both`
    (`changed() = "fanout", want "both"`), and the other marks-identity-missing row likewise.
  - mm-vcopy-cr13-no-reconcile-on-recovery (re-cut): `--- FAIL: TestADeletedRecordDoesNotComeBackAfterARepair (20.61s)`,
    its two envoy_fanout rows (`marks_restore_deleted_live_test.go:63: the copy with no prior reads {... Pending:...}, want a tombstone`).
  - mm-vcopy-cr18-missing-deletes (re-cut): `--- FAIL: TestAMissingIdentityRecordCountsAsAChange/both_identity_records_missing (270.51s)`
    (`marks_restore_identity_live_test.go:47: ... gave up waiting for the record's copy to be written`); the later rows
    then failed only for the 300 s binary deadline.
  - CR74 scaled: `--- PASS: TestMarksVCopy15CR74 (22.81s)`.
  - CR74 scaled under mm-vcopy-cr74-prior-absent-over-live-copy: `--- FAIL: TestMarksVCopy15CR74 (22.90s)`:
    `marks_vcopy15c_live_test.go:53: after the refusal ses_cr74's copy reads {...}, want binding 1's tombstone`; `:60`
    the later binding-1 mark answered applied; `:63` a record of binding 1 N 2 stands (the control's "the late mark
    creates a record").
  - CR74 record: `--- PASS: TestMarksVCopy15CR74 (23.61s)`.

## Checks run
- `gofmt -l` of every Go file I touched: clean (no output).
- `git apply --check` (shared tree): mm-vcopy-cr74-prior-absent-over-live-copy, mm-vcopy-cr75-change-by-other-record-only,
  mm-vcopy-cr75-override-without-marks-identity, and the re-cut cr13 and cr18: all apply. Every other control on
  `scan/marks_restore.go` applied when checked after my edits there.
- No CR75 run yet (it needs the writer, which needs INFRA-9901's codec in a compiling tree).

## Where to resume
1. Red batch in flight (bg job, may have finished): scratch tree `/legion/scratch/tmp/rules20.0AJp/tree` (31bcd028 +
   my files; its `marks_restore.go` is the deliberate red form: old change rule, old codec reader, unfixed
   heldBefore), log `/legion/scratch/tmp/rules20.0AJp/run1-red.log`, command:
   `podgo.sh go test -tags natslive -count=1 -parallel 1 -timeout 300s -v -run '^(TestTheReconcileChangeDecisionTable|TestAHeldSessionsStoredChangeAgreesWithItsIdentities|TestARefusedCreateOverADeposedLiveCopyRestoresItsPrior)$' ./internal/fanout/scan/`
   (from its packages/envoy). Expected: the change table's new rows FAIL, the held test's CR75 row FAIL, the Q1 row
   PASS (code already holds Q1; report that it passes before any change, and prove the row by its control).
2. Green: fix `heldBefore` in the shared tree (under `MarkHeldChangeFanout` set `before.Marks = ids.now.Marks`), copy
   `marks_restore.go` to the scratch tree, there revert only the reader closure to `DecodeIdentityRecord` (31bcd028
   lacks FanoutIdentityRecord), rerun the batch: all PASS. Then each control: `git apply`, run its named test, see the
   FAIL line, `git apply -R` (cr74 on the Q1 row; cr75 pair on the two unit tests; re-cut cr13/cr18 on their tests).
3. When Main sends a compiling snapshot: make a worktree at it, copy my files, run
   `TestTheGatesLastStepWritesFanoutIdentityUnderTheMarksIdentity` red, then change `marks_zero.go` `writeIdentity`
   for fanout-identity to write `FanoutIdentityRecord{StreamID: fanout, MarksStreamID: marks}` (passing r.marks from
   endReconcile and settleNeverOn) and skip only where both fields already match; run it green.
4. Rig cases: vet markcheck once, commit my files on the snapshot in a worktree, push to
   `refs/heads/scratch/INFRA-9512-rules20`, run `remote-case.sh Copy15CR74 scaled` and `Copy15CR75 scaled` in one
   `--sh` job, then record runs; then the controls in one job (per control apply, `git diff --stat`, the `--- FAIL:`
   line, `apply -R`). CR75 needs step 3's writer; CR74 runs on 31bcd028.
5. Rule 3 as listed above.
6. Gazelle (caller): new files `scan/marks_restore_change_test.go`, `scan/marks_answer_prior_live_test.go`,
   `scan/marks_zero_fanoutid_live_test.go`, `markcheck/marks_vcopy15c_live_test.go`.
