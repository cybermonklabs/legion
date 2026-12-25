# Report: block mm-restore, items 13-28 of report-mm-restore.md's "Where to resume" (MmRestoreC) — PARTIAL (second turn stopped at the request budget; see "Where to resume")

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel. No edit to
`scan/marks_restore.go` (no item so far needed code; every control below is a patch only).
Scratch: `/legion/scratch/tmp/impl9512/mmrestoreC.8Mje`: `ctl.sh` (`sync`/`save`/`make`/`prove`/`run` on a copy of
packages/envoy under `repo/`, `GOWORK=off`; logs `run-<name>.log`, `prove-<name>.log`), `prep.sh` (`take`/`make`: drafts a
control against the shared tree's current file in `prep/` and writes the patch, without touching the shared tree);
headers `h-<name>.txt`. The shared tree did not build for part of this turn (`scan/marks_zero.go:1419:
z.repair.seenMarks undefined`, MmZero's work in progress), so runs were made in the copy.

## Files changed (all new test code or control patches)
- `scan/marks_restore_fence_live_test.go` (new): TestTheReconcileWaitsForItsFence (item 13); helpers `lastSeqBefore`,
  `recordsUpTo`.
- `scan/marks_restore_gate_live_test.go` (new, item 15): TestTheGateOpeningReadsTheEndsAgain, rows: an end put while a
  repair's gate is shut; CR70 (an end before marks-reconciled against a record the repair lost); an end put while
  marks-identity cannot be read (fake clock); an end put while its session is held in markheld; the views refilled
  when the gate opens (envoy_fanout restored without the copy, fake clock past 3 x AbsenceLimit, no retirement).
  Helpers `identityUnreadable`, `awaitGateHeld`, `endsStepSeesTheGate`, `awaitEndAnswerWithin`.
- `scan/marks_restore_full_live_test.go` (new, item 14): TestAFullBucketHoldsOnlyThePartitionsMarkWork, rows "the fence
  put refused" and CR16 "a forward write refused" (a 64-project, 256-byte-title record forward beside a record to
  delete); helpers `fillMarksAfterRestore`, `raiseMarksLimit`, `bigRecord`. Controls added:
  `mm-vcopy-cr16-drop-refused-forward`, `mm-vcopy-cr16-forward-before-delete` (not yet proven; the CR16 row not yet
  run). The held-reconcile alert observation of CR16 is not part of the row (the alert rule is judged elsewhere).
- `scan/marks_restore_heldendc_live_test.go` (new, item 20): TestAHeldSessionsSettlingDerivesEndCAgain, rows 1-4 (row 4,
  a written-back pending view decided by the owner's retry, queued in `batch2.sh`).
- `scan/marks_restore_kept_live_test.go` (new, item 22): TestARepairUnderAKeptConnectionShutsTheGate.
- `scan/marks_restore_heldcrash_live_test.go` (new, item 23): TestACrashBetweenHeldDeleteAndMarkheldPurge.
- `scan/marks_restore_held_live_test.go` (the first worker's file): TestAnUnreadableSessionKeyHoldsOnlyItsSession now
  runs rows: its first body as `unreadableUnderFanoutAlone`, and CR21's rows through `unreadableUnderMarks` (a record
  unreadable under a new identity of envoy_session_marks; the held session's owner paused at BeforeCreateHeld); helper
  `generationOf` (item 24). TestEveryHeldMarkerIsSettledOrSwept gains CR22's row "envoy_fanout started empty beside a
  held key" (item 25).
- `scan/marks_restore_undecodable_live_test.go` (the first worker's file): rows of an undecodable record under
  envoy_session_marks repaired alone and envoy_fanout restored alone, and at a running owner's decision of a mark and
  of an end (item 26).
- `scan/marks_restore_identity_live_test.go` (the first worker's file): CR52 rows of TestAMissingIdentityRecordCountsAsAChange
  (envoy_fanout's ends-identity missing beside a differing one, both missing, missing beside an equal one); helper
  `endsRestoreWake` (item 27).
- `scan/marks_restore_deleted_live_test.go` (new, item 16): TestADeletedRecordDoesNotComeBackAfterARepair, rows CR10
  (envoy_fanout restored from before the deletes), CR13 (recovered in place by `fanouttest.Reidentify` without the
  tombstones), CR19 (a repaired record with neither copy nor tombstone, beside a pending-only key).
- `scan/marks_restore_repair_live_test.go` (the first worker's file): rows CR11 ("envoy_fanout alone from an older
  backup") and CR14 ("both buckets recovered") added to TestARepairLosesNoAppliedMark, and its doc comment (item 17).
- `scan/marks_restore_refused_live_test.go` (new, item 18): TestAnEnvoyFanoutRestoreWritesARefusedCreateBack, rows "a
  refused create" and CR12 "a refused raise"; helper `refusedRestore`.
- `scan/marks_restore_rule1_live_test.go` (new, item 19): TestDecisionFourRuleOneAtReconcile, rows "after both
  identities change" (own retirement after / before the mark, end (b), absence, generation-0 retired, generation-0
  live, RestoredUntouched 3) and "heads that keep Lost"; helper `recoverBoth`.
- `controls/` (new patches, all `git apply --check` clean on the shared tree when written): `mm-vcopy-no-fence`,
  `mm-vcopy-cr32-accept-below-f`, `mm-vcopy-no-reread-at-gate`, `mm-vcopy-cr70-answer-under-gate`,
  `mm-vcopy-cr13-no-reconcile-on-recovery`, `mm-vstorage-no-copies`, `mm-vcopy-gate-no-view-refill`,
  `mm-vcopy-core-unknown-as-live`, `mm-vcopy-fence-retry-per-rewake`, `mm-vlongstop-c-not-on-settle`,
  `mm-restore-c-on-markheld-settle-only`, `mm-vcopy-identity-on-connect-only`, `mm-vcopy-cr21-gate-before-held`,
  `mm-vcopy-cr21-ended-before-gates`, `mm-vcopy-undecodable-answered`, `mm-vcopy-undecodable-reconciled`,
  `mm-vcopy-cr52-missing-ends-no-change`.

`gofmt -l` on my files: no output (it names `scan/marks_restore_storedend_live_test.go`, not mine). `go vet -tags
natslive ./internal/fanout/scan/` clean in the copy with my files (shared tree: not buildable at that moment, see above).

## Tests
| Test | Red | Status (time) |
| --- | --- | --- |
| TestTheReconcileWaitsForItsFence (rows: a frozen leader answering from before the barrier; CR32 record reads from a copy short of the fence) | mm-vcopy-no-fence fails both rows; mm-vcopy-cr32-accept-below-f fails the CR32 row | PASS (copy) 51.0 s, rows 21.8 / 29.2 s under the pod's load at 01:41 (other workers' tests running); 24.8 s, rows 11.3 / 13.5 s at a quieter moment (shared tree, first cut). The CR32 row is over 25 s under load: almost all of it is the rig's start and stop |
| TestTheGateOpeningReadsTheEndsAgain (rows: gate shut by a repair; CR70; marks-identity unreadable; held in markheld; views refilled when the gate opens) | mm-vcopy-cr70-answer-under-gate fails the CR70 row; mm-vcopy-no-reread-at-gate failed the CR70 row (first proof); both being proven again, with mm-vcopy-gate-no-view-refill | PASS (copy, 02:3x) 91.3 s, rows 24.0 / 25.3 / 15.8 / 15.0 / 11.2 s. The first two rows hold the reconcile at `BeforeReconcileSession` and lift the writer hold at once (an earlier cut that kept the writer hold for seconds met the MmZero hang below), and wait two ends-step passes (2 s) before the end put, so the end is not taken before the ends step reads the shut gate. Row 2 is 0.3 s over 25 s under load: to re-time |
| TestADeletedRecordDoesNotComeBackAfterARepair (rows CR10, CR13, CR19) | mm-vcopy-cr13-no-reconcile-on-recovery fails CR10 and CR13 | PASS (copy) 35.6 s, rows 14.3 / 8.7 / 12.6 s |
| TestARepairLosesNoAppliedMark, rows CR11 / CR14 | rows written after the code; mm-vstorage-no-copies fails its first row (the Verification names that row) | PASS (copy) rows 17.5 / 13.5 s |
| TestAnEnvoyFanoutRestoreWritesARefusedCreateBack (rows: a refused create; CR12 a refused raise) | not yet (no control named; see "Where to resume") | PASS (copy) 44.9 s, rows 22.5 / 22.4 s |
| TestDecisionFourRuleOneAtReconcile (rows: after both identities change; heads that keep Lost) | mm-vcopy-core-unknown-as-live written, being proven | "heads that keep Lost" PASS 10.4 s; "after both identities change" failed once at `:71: the restored untouched records number 4, want the 3 that stand` (MarkStats lag); MmZero fixed `MarkStats.RestoredUntouched` (marks_zero.go untouchedLocked) and reports the row PASS 16.29 s on the shared tree, unchanged |
| TestAFullBucketHoldsOnlyThePartitionsMarkWork | mm-vcopy-fence-retry-per-rewake written | first run failed at setup (roles-fence larger than the stream's message size); fixed, to run again |
| TestAHeldSessionsSettlingDerivesEndCAgain (rows 1-3) | mm-vlongstop-c-not-on-settle, mm-restore-c-on-markheld-settle-only being proven | PASS (copy) 42.0 s, rows 14.5 / 19.5 / 8.0 s |
| TestARepairUnderAKeptConnectionShutsTheGate | mm-vcopy-identity-on-connect-only being proven | PASS (copy) 11.6 s |
| TestACrashBetweenHeldDeleteAndMarkheldPurge, TestAnUnreadableSessionKeyHoldsOnlyItsSession (CR21 rows), TestEveryHeldMarkerIsSettledOrSwept (CR22 empty row), TestAnUndecodableKeyAppliesNothing (new rows), TestAMissingIdentityRecordCountsAsAChange (CR52 rows) | controls written | not yet run |

## Controls
| Control | Test | Failing line |
| --- | --- | --- |
| mm-vcopy-no-fence (no fanout-fence put, so nothing is fenced) | TestTheReconcileWaitsForItsFence | both rows: `marks_restore_fence_live_test.go:147: while every answer is short of the fence the reconcile settled ses_fence_0` |
| mm-vcopy-cr32-accept-below-f (Derived; store's multi_last read accepts an end of batch below F) | same, CR32 row | `marks_restore_fence_live_test.go:147: while every answer is short of the fence the reconcile settled ses_fence_0` (9.9 s) |
| mm-vcopy-no-reread-at-gate (no ReadAgain at the gate's opening or after a missed end) | TestTheGateOpeningReadsTheEndsAgain | gate-shut and CR70 rows: `marks_restore_gate_live_test.go:138: 15s on, fan-out has not answered the end key end.theorem-session.ses_gate_end_0`; identity row: `:180: 15s after marks-identity read again the end has not applied` |
| mm-vcopy-cr70-answer-under-gate (ends taken and answered under a later gate) | same, CR70 row | `marks_restore_gate_live_test.go:131: while the gate is shut: fan-out answered the end key end.theorem-session.ses_gate_end_0 with {... Absent:true ...}, want no answer` (19.6 s) |
| mm-vcopy-cr13-no-reconcile-on-recovery (a new envoy_fanout identity read as no change; only a missing fanout-identity counts) | TestADeletedRecordDoesNotComeBackAfterARepair, CR10 and CR13 | `marks_restore_deleted_live_test.go:63: the copy with no prior reads {Record:<nil> Tombstone:<nil> ... Pending:0x... Version:1 ...} (found true), want a tombstone` (both rows) |
| mm-vstorage-no-copies (the reconcile reads no copy) | TestARepairLosesNoAppliedMark, "from a backup before the ends" | `marks_restore_repair_live_test.go:57: after the repair the mark applied after the backup reads {...} (found false), want it standing at N 1`; `:64` for the three ended marks |
| mm-vcopy-gate-no-view-refill (views loaded at activation only: no refill at the gate's opening, no view set by the reconcile's settle of a copy) | TestTheGateOpeningReadsTheEndsAgain, views row | first proof: `marks_restore_gate_live_test.go:246: ... gave up waiting for the view standing again once the gate opened ...; last read: <nil>` (at the binary's deadline); the wait is now bounded at 10 s, to be proven again for the line |
| mm-vlongstop-c-not-on-settle (end (c) derived only at start, takeover, gate opening and accepted heads: an unsettled check dropped, no end (c) on a view set, none on a held settle) | TestAHeldSessionsSettlingDerivesEndCAgain | first row: `marks_restore_heldendc_live_test.go:67: once the held session settled: 5s on, the record of ses_heldc_0 is {... Ended:<nil> ...}, want it ended (c) at N 1`; also the listed row at `:90` |
| mm-restore-c-on-markheld-settle-only | same, rows 3 and 4 | first cut failed row 1 too (an unsettled check dropped before the unhold reached the partition); revised to keep the check of a markheld session waiting; to be proven again |
| mm-vcopy-identity-on-connect-only (the reconcile takes envoy_session_marks' identity from the adapter, read at its connect) | TestARepairUnderAKeptConnectionShutsTheGate | `marks_restore_kept_live_test.go:45: 20.06s after the repair marks-reconciled does not name the new identity ...: the owner has not reconciled under it` (28.7 s) |
| mm-vcopy-core-unknown-as-live (end (c)'s heads take a context the core holds unknown for live) | TestDecisionFourRuleOneAtReconcile, "heads that keep Lost" | `marks_restore_rule1_live_test.go:90: testwait: ... gave up waiting for the record of ses_rule1_lost_after_0 ended (c) ...; last read: {... Ended:<nil> ...}` (at the binary's deadline) |
| mm-vcopy-fence-retry-per-rewake | TestAFullBucketHoldsOnlyThePartitionsMarkWork | first proof invalid (the test's setup failed); queued again in `batch2.sh` |
| mm-vcopy-cr21-gate-before-held, mm-vcopy-cr21-ended-before-gates, mm-vcopy-cr21-held-not-recreated, mm-vcopy-undecodable-answered, mm-vcopy-undecodable-reconciled, mm-vcopy-cr48-no-purge, mm-vcopy-cr52-missing-ends-no-change, mm-vcopy-cr72-no-reanswer, mm-vcopy-cr29-no-series, mm-vcopy-cr29-unreadable-as-changed, mm-vcopy-cr30-purge-no-gen, mm-vcopy-cr30-purge-no-wake (and mm-vcopy-cr22-no-held-listing against the new CR22 row) | their tests | written, queued in `batch2.sh` |

## Departures, readings and findings
- Item 13, "a frozen fixture leader": the proxy rewrites every STREAM.INFO answer of KV_envoy_session_marks to a last
  sequence from before the barrier (the snapshot's last sequence, then the restore's reconcile-gen put minus one) and
  answers each multi_last record read with the restored record and an end of batch at that sequence (copy rules,
  "The fence": a leader that lost its quorum answers both). The row waits until two mark.* listings were answered
  after the lift, then checks for 2 s that nothing settled; the settle is observed through `MarksHooks.ReconcileSettled`.
- Item 15: the markheld row's end is taken onto the retry list and waits (MarkPending ReconcileUnsettled), then
  applies when the settle makes it due; it is not re-read through `EndReader.ReadAgain`. The outcome the block names
  (applies once the hold ends) is what the row checks.
- Item 15, views-refill row: in the current code the reconcile's `settleAct` already sets each settled session's view,
  so a control that only drops `refillViews` cannot fail that row; `mm-vcopy-gate-no-view-refill` drops both (views
  loaded at activation only). The row runs on a fake clock past 3 x AbsenceLimit.
- Item 15, the gate rows wait two ends-step passes (2 s) after the gate is seen shut before the end put, so the
  ends step has read the shut gate and does not take the end onto its retry list (which would apply it without
  `ReadAgain`).
- Item 16, CR13 control: no code path distinguishes a forced recovery from a restore, so the control reads any new
  envoy_fanout identity as no change (Derived).
- Item 19: `marks.EndCDue` ignores whether the retirement came before or after the mark, so the "after/before" rows
  differ only in the order the test writes the retirement and the record.
- Item 20, controls: the retry list re-derives an end (c) a reconcile hold deferred (endWait, backoff 1 s up), so
  both controls also drop such a deferred check (`mm-restore-c-on-markheld-settle-only` keeps it for a markheld
  session) — otherwise the retry, not the settle, would derive it.
- Item 22: the test bounds the identity read at 20 s (the code reads it every 5 s; the spec allows bucketCheckEvery).
- Item 23: the restart's state after "a crash" and after "a lost answer" between held.<sid>'s delete and
  markheld.<sid>'s purge is the same (markheld.<sid> standing, no held.<sid>, record and copy readable), so the test
  plants that state and starts an owner; it passes on the current code, and no control is named for it.
- Item 24: TestAnUnreadableSessionKeyHoldsOnlyItsSession's first body is now its first row (func
  `unreadableUnderFanoutAlone`, unchanged), so the first worker's controls mm-vcopy-cr20-* fail at lines moved by the
  split; to be re-proven for the lines.
- Item 28: rows added to MmEndsB's file at MmEndsB's agreement; MmEndsB re-proved its two keep controls for the moved
  lines (mm-vcopy-keep-from-write `:80`, mm-vcopy-never-delete-end-key `:82`).
- MmZero finding (reported by Main): with `fanouttest.RestoreMarks`' writer hold standing for a few seconds, partition
  0's raise of reconcile-gen was sent during the hold, drew no answer, and did not return for 74 s
  (`run-gatedbg.log`); my rows lift the hold at once, as the first worker's do.
- MmZero fixed `MarkStats.RestoredUntouched` lag (item 19's count of 4 where 3 stand).

## Where to resume
1. Read `batch2.sh`'s logs (`run-full.log`, `run-heldc4.log`, `run-heldcrash.log`, `run-held.log`, `run-held22.log`,
   `run-undec.log`, `run-cr52.log`, `run-removals.log`, `run-unreadid.log`, and each `prove-<name>.log` it names);
   fix any failing row and re-prove.
2. Re-prove for their lines: mm-vcopy-gate-no-view-refill (bounded wait), the first worker's mm-vcopy-cr20-* (row split).
3. Not written: CR16 row of item 14 (forward write refused for room; controls mm-vcopy-cr16-drop-refused-forward,
   -forward-before-delete, -writeback-refused-forward, -retry-per-rewake) and "a partition that stops copying or retires
   a marked context while its reconcile waits for room"; the second and third union variants of item 24; CR23's second
   run of item 25 (deposed owner paused at BeforeCreateMarkheld; control mm-vcopy-cr23-markheld-outside-batch); CR71's
   failed-delete and third-run rows (controls mm-vcopy-cr71-*) and CR72's envoy_session_ends half (in
   TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey, after MmEndsC's rows; tell MmEndsC first); the
   mm-vcopy-purge-marks-bucket-identity control of item 21.
4. Re-time the rows over 25 s when the pod is quieter; shorten their waits where they stay over.
5. Run every test of this report in the shared tree once it builds, one at a time.
6. `batch2.sh`'s first run is void: `rsync` is a shell function of the agent's shell, not a binary, so the script
   synced nothing and ran the copy's older files ("no tests to run"). The script now copies the tree with `cp -a`;
   run it again (`batch2.sh`, about an hour, one go test at a time). Also add to it: TestAFullBucketHoldsOnlyThePartitionsMarkWork's
   CR16 row with `mm-vcopy-cr16-drop-refused-forward` and `mm-vcopy-cr16-forward-before-delete`, and the first
   worker's mm-vcopy-cr20-* re-proofs. MmRestoreD added 4 lines to `settleAct` before the forward write's put (a
   standing view posted before an ended forward record): re-cut any control whose hunk touches settleAct if it no
   longer applies (`git apply --check`).

# Third worker (MmRestoreE): items 13 to 28 continued

Scratch: `/legion/scratch/tmp/impl9512/mmrestoreE.M7S1` (`ctl.sh run|copy|prove|check`; logs `run-<name>.log`,
`prove-<name>.log`). Runs are in the shared tree, one `go test` at a time, `-tags natslive -parallel 1 -count=1`;
controls are proven in `repo/` (a copy of packages/envoy taken just before), then reversed.

## Runs (shared tree)
| Test / row | Result (time) |
| --- | --- |
| TestAFullBucketHoldsOnlyThePartitionsMarkWork (first run, before my changes) | FAIL 174.8 s: fence row `marks_restore_full_live_test.go:124: gave up waiting for fan-out's answer to the end key ...`; CR16 row reached only its setup before the binary's deadline |
| same, writer hold lifted at once, fence put held instead | FAIL 182.5 s: fence row `:156` the same wait (the ends step's read of ends-identity on the pinned connection unanswered for 2 minutes, stack in `run-full.log`) |
| same, fence row alone in the copy with a 4 KB roles-fence | PASS 33.0 s (over 25 s; most of it is the rig's start) |
| TestACrashBetweenHeldDeleteAndMarkheldPurge (first real run: the second worker's run was void) | FAIL 121.2 s on the code then: `marks_restore_heldcrash_live_test.go:46: gave up waiting for the session counted settled` (MarkPending answered ReconcileUnsettled with held count 0: a held session the activation's markcopy.* listing named stayed in the unsettled set, its ends waiting for ever; fixed in `settleOneHeld`) |
| TestACrashBetweenHeldDeleteAndMarkheldPurge, after the fix | PASS 15.98 s |
| TestAFullBucketHoldsOnlyThePartitionsMarkWork, 4 KB roles-fence (shared tree) | fence row PASS 38.61 s (over 25 s: ~28 s of it is the world's start before the restore, under the pod's load); CR16 row FAIL at setup: `marks_restore_full_live_test.go:198: encode the copy of ses_full_forward_0: ... projects holds "project-00-ppp...", which fails PROJECT_KEY_PATTERN` (fixed: `bigRecord` now uses `P%09d` keys; not yet run again) |
| CR16 row alone after the key fix | PASS 13.45 s (copy: the shared tree's scan tests do not build, `marks_put_live_test.go:261: writtenBack redeclared`, MmFrontier's new `marks_frontier_predicate_live_test.go`; the copy leaves that one file out) |
| fence row alone, copy, with step laps | PASS 23.45 s (laps under Departures) |
| TestAnUndecodableKeyAppliesNothing / "an undecodable record at the decision of a mark and of an end" (item 26 hold) | red before `holdUndecodable`: FAIL 63.7 s `:201 gave up waiting for markheld.ses_undecodable_decision_0 under the change none`; after: PASS 20.09 s (copy) |
| TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge, CR71 rows (shared tree) | PASS 134.9 s: "a failed delete made at the next walk" 46.01 s, "a restart past the keep" 48.96 s, "a takeover past the keep" 39.92 s (each over 25 s: to re-time) |
| TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey / "an answered end key a restore brought back" (CR72 ends half) | PASS 15.63 s |
| TestAnUnreadableSessionKeyHoldsOnlyItsSession, all 6 rows (first real run of rows 2-6) | PASS 250.4 s: rows 9.32 / 77.78 / 95.60 / 20.63 / 17.25 / 29.80 s. Rows 2 and 3 waited 57 s between the hold and the forward write: a defect (next line) |
| (finding) | the reconcile's held read (`settleHeld`) is scheduled by `r.heldAt`; a pass with no held session schedules it a minute on (`identityReadAgain`), so a session the next pass holds (`holdSession`) is first read again up to a minute later. Fixed: `holdSession` sets `r.heldAt` to now |
| rows 2 and 3 after that fix | PASS 54.9 s: 22.70 / 32.18 s (row 3 over 25 s: to re-time) |
| TestEveryHeldMarkerIsSettledOrSwept, 4 rows (CR22 empty row and my CR23 row run for the first time) | PASS 90.27 s: 21.78 / 23.97 / 23.34 / 21.18 s (the first row took 4.3 s in the first worker's run: the pod's load) |
| TestAHeldSessionsSettlingDerivesEndCAgain, 4 rows | rows 1-3 PASS 26.92 / 24.89 / 19.38 s; row 4 "a written-back view decided by the owner's retry" (first real run) FAIL 34.24 s `marks_restore_heldendc_live_test.go:110: ... the record ... is {... N:1 ... Ended:... Version:2}, want it ended (c) at N 2`. In the copy: the retry is answered `refused: not_owner` and the record is ended Case m at N 1: the retry's owner read confirms no live head and mm-rules' ApplyMark decides that first (EndMThenRefuse; MmMoveback confirmed it is not retire's hook). Main relayed the architect's ruling (plan v65, option a): keep the core; split the row: row 4 with a context of another binding of the owner live (the retry applies, end (c) at N 2) and row 4b with no context left (ended (m) at N 1, retry refused not_owner) |
| TestAnUndecodableKeyAppliesNothing, 8 rows (rows MmRestoreC added run for the first time) | PASS 132.22 s: 23.30 / 17.10 / 19.51 / 22.30 / 15.88 / 9.79 / 12.55 / 11.79 s |
| TestAHeldSessionsSettlingDerivesEndCAgain, the split rows 4 and 4b | PASS 22.92 s: 11.53 / 11.38 s |
| TestAMissingIdentityRecordCountsAsAChange, 6 rows (CR52 rows run for the first time) | rows 1-5 PASS 7.80 / 10.94 / 10.08 / 9.41 / 8.93 s; row "envoy_fanout's ends-identity missing beside an equal one" FAIL 227.27 s `marks_restore_identity_live_test.go:92: gave up waiting for envoy_fanout's ends-identity written again`: MmZero's `endsRule` returned with no change and never wrote the missing record, and `endsIdentityNamed` then answers no end. Reported; MmZero fixed `endsRule` (writes the missing record beside an equal one, no wake, no purge) and reports the row PASS 10.24 s in the shared tree |
| TestAnUnreadableIdentityHoldsTheReconcile, 3 rows (first real run) | PASS 158.65 s: 12.55 / 72.38 / 73.72 s. Rows 2 and 3 ran on the real clock and so waited the reconcile's minute between identity reads (the spec's "read again once a minute"); they now run on `runFast` (a fake clock a second ahead each tenth of a second) |
| rows 2 and 3 on `runFast` | PASS 48.94 s: 19.41 / 29.52 s; row 3's wait past UnreadablePurgeAfter then cut from 4 s to 1 s (10 fake seconds) |
| TestTheEndKeyKeepCountsFromTheAnswer (CR72 envoy_fanout half, MmRestoreC's row; its earlier PASS was the void batch's old files) | row 1 PASS 20.03 s; row "envoy_fanout restored without the later answered key" FAIL twice (251.3 s, then 92.1 s alone): `marks_removals_live_test.go:109: gave up waiting for the end key answered again; last read: 1`. Root cause (diagnostic logs in the copy, `crun-cr72dbg.log`): the new owner does answer again (EndAct with an Answer, published at 04:26:45, 5 s after the first) and writes the answered key anew, but the answer's message id is `marks.EndAnswerID(...)`, the same as the first answer's (`envoy-fanout:end_answer:c1cf...`), so the bus stream's duplicate window keeps one message; the row counted lane messages. The row was wrong, not the code: it now reads the re-answer as the answered key written anew (answered_at after the restart, end_seq the key's) and counts the keep from that answered_at |
| same, after the row's fix | PASS 39.64 s: 24.60 / 15.04 s |
| TestAMissingIdentityRecordCountsAsAChange, CR52 rows after MmZero's endsRule fix | PASS 21.08 s: 6.02 / 6.29 / 8.77 s |

## Controls proven
| Control | Test | Failing line |
| --- | --- | --- |
| mm-restore-held-purge-twice (new; the settle purges markheld.<sid> a second time) | TestACrashBetweenHeldDeleteAndMarkheldPurge | `marks_restore_heldcrash_live_test.go:58: markheld.ses_held_crash_0 was purged 2 times, want once` (10.8 s) |
| mm-vcopy-cr72-no-reanswer | TestTheEndKeyKeepCountsFromTheAnswer, "envoy_fanout restored without the later answered key" (the row as fixed) | `marks_removals_live_test.go:116: gave up waiting for the end key answered again; last read: []` (77.7 s, to the deadline) |
| mm-vcopy-delete-before-key (mm-ends' control, against my CR72 ends row) | TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey, "an answered end key a restore brought back" | `marks_removals_live_test.go:311: the ended record went while the restored end key at 1 stands` (36.3 s) |
| mm-vcopy-cr52-missing-ends-no-change (MmRestoreC's cut did not fail its row: with `missing` false, the rule's unreadable branch still stored the wake; re-cut to clear changed and unreadable where a record is missing, header kept) | TestAMissingIdentityRecordCountsAsAChange, "envoy_fanout's ends-identity missing beside a differing one" and, alone, its named row "both ends-identity records missing" | `marks_restore_identity_live_test.go:86: gave up waiting for the restore wake of envoy_session_ends' identity ...; last read: false` (79.6 s; the named row 67.8 s) |
| mm-vcopy-fence-retry-per-rewake | TestAFullBucketHoldsOnlyThePartitionsMarkWork, "the fence put refused" | `marks_restore_full_live_test.go:148: gave up waiting for marks-reconciled to name envoy_session_marks' identity ...; last read: {MarksStreamID: ... Generation:2}` (76.7 s, to the deadline) |
| mm-vcopy-cr16-drop-refused-forward | same, "a forward write refused" | `marks_restore_full_live_test.go:207: gave up waiting for the delete, and the held series to read the refused forward write; last read: []` (68.8 s) |
| mm-vcopy-cr16-forward-before-delete | same row | `marks_restore_full_live_test.go:207: ... the delete, and the held series to read the refused forward write; last read: [{Step:reconcile_put Key:}]` (the forward held, the delete never made; 69.1 s) |
| mm-vcopy-cr16-writeback-refused-forward (first cut wrote back at the copy revision read before the put, which the put had moved: its write-back was refused and the row passed; re-cut to read the copy's revision again) | same row | `marks_restore_full_live_test.go:207: ... the delete, and the held series to read the refused forward write; last read: []` (70.6 s) |
| mm-vcopy-cr16-retry-per-rewake | same row | `marks_restore_full_live_test.go:224: gave up waiting for the record of ses_full_forward_0 at N 2; last read: {... N:1 ...}` (70.3 s: the forward not put again within the run after the raise) |
| mm-vcopy-full-stops-copying (new) | same test, "the fence put refused" | `marks_restore_full_live_test.go:130: gave up waiting for fan-out's answer to a mark of ses_full_refused_0 at N 1` (71.0 s: with the pull stopped the mark is not even decided, before the copies check) |
| mm-vcopy-cr71-no-start-walk (new) | TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge, "a restart past the keep" and "a takeover past the keep" | both: `marks_removals_live_test.go:877: gave up waiting for the first walk's delete of the expired end key; last read: true` (103.7 s / 102.7 s) |
| mm-vcopy-cr71-answers-before-start-walk (new) | same test, "a restart past the keep" and "a takeover past the keep" | both: `marks_removals_live_test.go:868: while the first walk's listing is held: fan-out answered the end key end.theorem-session.ses_past_keep_other_0 with {... Ended:...}, want no answer` (22.0 s / 29.9 s) |
| mm-vcopy-cr71-answered-left (new) | same test, "a failed delete made at the next walk" | `marks_removals_live_test.go:804: the failed delete was made again 6.01767472s after it failed, want at the next walk, 3s on` (24.3 s): the answered key the walk leaves is purged only by a later walk, which finds its end key gone |
| mm-vcopy-cr71-walk-end-keys (new) | same test, "envoy_fanout restored with an answered key whose end key went" | `marks_removals_live_test.go:590: 15.099025244s after the restart the restored answered.theorem-session.ses_answered_restored_0 stands, want it purged by the walk` (39.8 s) |
| mm-vlongstop-c-not-on-settle (re-cut, header kept) | TestAHeldSessionsSettlingDerivesEndCAgain | rows 1, 3 and 4: `marks_restore_heldendc_live_test.go:71: once the held session settled: 5s on, the record of ses_heldc_0 is {... N:1 ...}` (want ended (c)), `:94` (listed session), `:132` (the new row 4, N 2); the heads-collected row and row 4b pass, as they should |
| mm-restore-c-on-markheld-settle-only | same test, its named rows 3 and 4 | `marks_restore_heldendc_live_test.go:94: once the listed session settled: 5s on, the record of ses_heldc_listed_0 is {... N:1 ...}`; `:132` (row 4, N 2); rows 1, 2 and 4b pass |
| mm-vcopy-cr21-gate-before-held | TestAnUnreadableSessionKeyHoldsOnlyItsSession, "a record unreadable under a new identity of envoy_session_marks" | `marks_restore_held_live_test.go:386: marks-reconciled names the new identity while held.ses_unread_marks_0 is absent, want it created before the gate` (19.9 s) |
| mm-vcopy-cr21-ended-before-gates (MmRestoreC's cut put ended true and then raised again at once, so the row's 2 s look saw ended false and passed (33.4 s); re-cut: partition 0 ends the reconcile as soon as it has raised, before the gates; header reworded to say so) | same test, "the held session's owner paused before its held create" | `marks_restore_held_live_test.go:373: gave up waiting for the held session's owner to reach its held create` (76.6 s): with marks-reconciled naming both identities at once, the owner's reconcile never holds the session, so it never reaches its held create. The failure is real but comes before the row's ended check |
| mm-vcopy-cr21-held-not-recreated | same test, "held under envoy_fanout, kept unreadable through a repair of envoy_session_marks" | `marks_restore_held_live_test.go:199: marks-reconciled names the new identity ... while held.ses_unread_union_0 is absent, want it created again before the gate` (35.1 s) |
| mm-vcopy-cr20-settle-by-identities (first worker's; re-proof for moved lines) | same test, "envoy_fanout alone, a copy and a record unreadable" | `marks_restore_held_live_test.go:141: gave up waiting for the ended copy to become a tombstone; last read: {Record:0x... Tombstone:<nil> ...}` (70.5 s) |
| mm-vcopy-cr20-no-gate-while-held (first worker's; re-proof for moved lines) | same row | `marks_restore_held_live_test.go:131: gave up waiting for marks-reconciled to name the current identities while both sessions are held; last read: {MarksStreamID: FanoutStreamID:... Generation:1}` (73.6 s) |
| mm-vcopy-cr23-markheld-outside-batch (new) | TestEveryHeldMarkerIsSettledOrSwept, "a deposed owner paused before its markheld create" | `marks_restore_held_live_test.go:540: the deposed owner's markheld.ses_held_deposed_0 create landed after owner B settled the session` (18.0 s) |

## Files changed
- `scan/marks_restore.go` (one line, `settleOneHeld`): the unhold of a settled held session also settles it
  (`restoreChange{unhold: true, settle: true}`), since reconcileAll keeps held sessions out of `r.left` and nothing
  else answered the listing that named them.
- `scan/marks_restore.go` (`holdSession`, one line and its comment): `r.heldAt = time.Time{}`, so a session held by a
  pass is read again at the next pass, not at the held read a pass with none held scheduled a minute on.
- `controls/mm-vcopy-cr71-no-start-walk.patch`, `-cr71-answers-before-start-walk.patch` (marks_ends.go),
  `-cr71-answered-left.patch`, `-cr71-walk-end-keys.patch` (marks_removals.go), `mm-vcopy-full-stops-copying.patch`
  (partition.go `receive`): new, not proven yet.
- `scan/marks_restore_full_live_test.go`: `fenceHeldStore`, `withFenceHeld`; both rows lift the restore's writer hold at
  once and hold the reconcile's fanout-fence put until the bucket is filled (and, in the CR16 row, one filler freed).
- `scan/marks_restore_heldcrash_live_test.go`: the partition starts through `startVia`, and the markheld purges are
  counted from the owner's publishes (`Proxy.RecordPublishes`), since a purge rolls the subject up and the stream keeps
  one marker however many purges landed; the settled wait's last read names MarkPending's type and the held count.
- `controls/mm-restore-held-purge-twice.patch` (new, item 23), `controls/mm-vcopy-cr16-writeback-refused-forward.patch`,
  `controls/mm-vcopy-cr16-retry-per-rewake.patch` (new, CR16's rows-table controls),
  `controls/mm-vcopy-purge-marks-bucket-identity.patch` (new, item 21; patches MmZero's `purgeUnreadable`).
- `controls/mm-vlongstop-c-not-on-settle.patch`: re-cut (its marks_restore.go hunk met my settleOneHeld line), header kept.
- `scan/marks_restore_undecodable_live_test.go`: the row "an undecodable record at the decision of a mark and of an
  end" also requires the session held in markheld.<sid> under none and in held.<sid>, held count 1 (item 26, the
  spec's "a decision of a mark or an end ... holds the session"); doc comment. Red on the code before:
  `marks_restore_undecodable_live_test.go:201: gave up waiting for markheld.ses_undecodable_decision_0 under the change
  none` (63.7 s, copy). PASS 20.09 s (copy) after, 12.55 s in the shared tree's full run of the test.
- `scan/marks_restore.go` `holdUndecodable` (new): a running owner's decision whose record does not decode holds the
  session as a plain start's reconcile does (markheld under none, held.<sid>, the hold posted), only where
  `markFamily` answers familyOwn; `scan/marks_apply.go` `readMark` calls it on a record or copy that does not decode
  (readMark serves the mark, end, retire (m) and removals decisions), doc comment.
- `scan/marks_restore_held_live_test.go`: new row "a deposed owner paused before its markheld create" in
  TestEveryHeldMarkerIsSettledOrSwept (CR23's second run, func `deposedOwnersMarkheldCreate`), doc comment; import
  `topology`; PASS 21.18 s. Control `controls/mm-vcopy-cr23-markheld-outside-batch.patch` (new; markheld.<sid>
  created by a plain create outside the owner batch), not proven yet. Also rows "an ended mark's live restored copy
  held through a repair" and "a restored tombstone above a later record held through a repair" in
  TestAnUnreadableSessionKeyHoldsOnlyItsSession (item 24's second and third union variants; helpers
  `heldThroughARepair`, `awaitMarkersGone`; import `nativeaccounts`): PASS 17.25 / 29.80 s. No red seen for them yet:
  they are the second tests of mm-rules' `mm-vcopy-cr21-settle-by-union-alone` and the block's
  `mm-vcopy-cr21-settle-first-change` (not in the tree).
- `scan/marks_removals_live_test.go` (MmEndsC's file, at its agreement): new row "an answered end key a restore
  brought back" in TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey (CR72's envoy_session_ends half, func
  `endedRecordWaitsForARestoredKey` after `endedRecordOfALostOpKey`), doc comment. PASS 15.63 s; its red is to be
  seen through the existing `mm-vcopy-delete-before-key` (no control is named for this half).
- `scan/marks_removals_live_test.go` (same agreement): CR71 rows in TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge:
  "a failed delete made at the next walk" (`failedDeleteMadeAtTheNextWalk`, `deleteFailsOnce` failing the first
  `DeleteEndKeyAt`, re-wake 3 s), "a restart past the keep" and "a takeover past the keep" (`activatedPastTheKeep`,
  re-wake 3 minutes, `BeforeAnsweredWalk(initial=true)` held, a second session's end put while stopped): PASS (times
  above).
- `scan/marks_restore_heldendc_live_test.go`: row 4 split as ruled (plan v65): rows "a written-back view decided by
  the owner's retry" (a context of another binding live: applied, end (c) at N 2) and "a written-back view whose last
  context retired, decided by the owner's retry" (ended (m) at N 1, refused not_owner); doc comment.
- `scan/marks_restore_unreadid_live_test.go`: rows 2 and 3 on `runFast` (new helper), row 3's sleep 1 s.
- `scan/marks_restore_full_live_test.go`: `rolesFenceBytes` (4 KB cap on the roles-fence), `bigRecord` with valid
  project keys.

## Departures and readings
- Item 14, a rig finding, for the rig's owner. Reproduction: `TestAFullBucketHoldsOnlyThePartitionsMarkWork`'s fence
  row (a world with `fanouttest.Options{MarksMaxBytes: 64 << 10}`, partition 0 activated by `w.activate`, so its
  pinned connection goes through its own `testnats.Proxy`), with `fillMarksAfterRestore` putting
  `fanouttest.PutRolesFence(t, w.ops, room)` where room = min(64 KiB - the stream's bytes - 1 KiB, the stream's
  MaxMsgSize - 1 KiB), about 62 KB (the earlier uncapped attempt was 63 741 bytes and the stream refused it, 10054
  message size exceeds maximum), then filler keys to the limit. Seen twice in the shared tree (02:41 and 02:59 UTC
  runs): after the gate opened, the owner's `$JS.API.STREAM.MSG.GET.KV_envoy_session_marks` request for
  `ends-identity` (`store.(*Marks).ReadMarksKey` from `endsIdentityNamed` in `walkAnswered`, on the pinned connection)
  had no answer for 1 and then 2 minutes (goroutine `[select, 2 minutes]` in `bus.Bounded` from `leaderStoredMessage`,
  stacks in `dbg-full.log` and `run-full.log`), so the end put under the gate was never answered before the binary's
  deadline. The same row with the roles-fence at 4 KB and filler keys for the rest passes (23.45 s). I did not find
  which message stalls the proxy's relay; `testnats` is mm-rig's code. The test caps the roles-fence at 4 KB
  (`rolesFenceBytes`); the fill still reaches full (the fence put is refused 10077 maximum bytes exceeded, and a mark
  is answered `refused: full`).
- Item 14, fence row time: 38.61 s in the shared tree under load; 23.45 s alone in the copy, where the laps were:
  world started 9.9 s, sessions and record 10.0 s, activated 10.3 s, restored and filled 11.2 s, fence held 15.3 s,
  under-the-gate checks 17.5 s, reconciled 18.5 s, end answered 20.8 s, done 21.3 s (then teardown). Nearly half is
  `startMarksWorld`, shared by every test of the package; the row's own steps take about 11 s.
- Item 14: the restore's writer hold drops the reconcile's fence put if it is sent during the fill, and a dropped put
  holds its writer until its request bound; the rows now lift the writer hold at once, as the other rows do, and hold
  the reconcile's fence put (`fenceHeldStore`) until the fill is done.
- MmRestoreC's report said item 23's test passed on the current code; that run was void ("no tests to run"). Its
  first real run failed on a real defect (above), now fixed.
- MmFrontier asked whether a running owner's decision over an undecodable mark.<sid> holds the session: it does not
  today (readMark errors, nothing posts a hold); I told it mm-restore owes it (item 26) and that I would message it
  when built.

## Where to resume
State when stopped (third turn, request budget). Every test of items 13 to 28 that I touched passes in the shared
tree; no test is known failing. Use `mmrestoreE.M7S1/ctl2.sh` (`-p 2`; `ctl.sh` is gone; the copy step no longer
drops any file). Controls proven this turn are in the table above (22 of them). Last proof in flight at the stop:
`mm-vcopy-cr23-markheld-outside-batch` on TestEveryHeldMarkerIsSettledOrSwept's CR23 row (`prove-mm-vcopy-cr23-markheld-outside-batch.log`).
1. Prove the rest, one at a time (`ctl2.sh copy` first if the tree moved; each header names test and command):
   mm-vcopy-cr23-markheld-outside-batch (if its log shows no failure), mm-vcopy-cr22-no-held-listing ("a held key a
   restore brought back"); mm-vcopy-undecodable-answered (re-cut; "an undecodable record at the decision ..."),
   -undecodable-reconciled, -cr48-no-purge (TestAnUndecodableKeyAppliesNothing); mm-vcopy-cr29-no-series,
   -cr29-unreadable-as-changed ("marks-identity unreadable under a repair"), -cr30-purge-no-gen, -cr30-purge-no-wake
   ("marks-identity unreadable past the purge", now on runFast), mm-vcopy-purge-marks-bucket-identity
   ("fanout-identity unreadable until a repair", runFast, 1 s wait); mm-vcopy-gate-no-view-refill,
   mm-vcopy-no-reread-at-gate (TestTheGateOpeningReadsTheEndsAgain); mm-restore-plain-undecodable-no-held (re-cut;
   TestAPlainRestartGatesNothing). Where a control does not fail its named row (three did not this turn:
   writeback, cr52, ended-before-gates), find why and re-cut it, keeping the header.
2. Re-time rows over 25 s (the rig's world start, about half of each row, is another worker's): CR71 rows 46.0 /
   49.0 / 39.9 s (try a 3 s keep for those rows), TestAnUnreadableSessionKeyHoldsOnlyItsSession row 3 32.2 s and the
   tombstone variant 29.8 s, TestAHeldSessionsSettlingDerivesEndCAgain row 1 26.9 s.
3. Final by-name run of every test of items 13 to 28 in the shared tree, one at a time, `-p 2`; then `go vet -p 2
   -tags natslive ./internal/fanout/scan/`, `gofmt -l` on my files, `ctl2.sh check`.

Checks at this stop: `gofmt -l` on my files: no output (last edit: the CR72 row). `go vet -p 2 -tags natslive
./internal/fanout/scan/` clean before the CR72 row's run (shared tree). `ctl2.sh check`: line below.
`ctl2.sh check` at this stop: `873 patches, 2 do not apply`: marks-on-accepted (service/settings.go:168) and mm-vmail-apply-while-off (scan/marks_loop.go:268), neither mine nor touching a file I changed; another worker's edits to those files moved them.

# Fourth worker (MmRestoreF): items 13 to 28, closing

Scratch: `/legion/scratch/tmp/impl9512/mmrestoreF.Iz4f` (`ctl2.sh` copied from MmRestoreE's, `-p 2`; `repo/` a copy of
packages/envoy taken at 05:33 UTC, single files copied in as they change). One `go test` at a time,
`-tags natslive -parallel 1 -count=1 -p 2`. Logs `run-<name>.log`, `prove-<name>.log`.

## Controls proven (this turn)
| Control | Test / row | Failing line |
| --- | --- | --- |
| mm-vcopy-cr22-no-held-listing | TestEveryHeldMarkerIsSettledOrSwept, both CR22 rows (as fixed) | `marks_restore_held_live_test.go:439: the reconcile settled ses_held_restored_0 with held.ses_held_restored_0 standing, want it deleted by the settle, not the minute sweep`; `:463` (ses_held_empty_0) (22.0 s) |

## Row fixes (a control passed its row)
- mm-vcopy-cr22-no-held-listing passed "a held key a restore brought back" (69.47 s): the row waited for held.<sid> to go
  with no bound but the binary's, and the owner's minute sweep (CR23) deleted it at 60 s. The row was wrong. Both CR22
  rows now take the reconcile's settle of the session (`MarksHooks.ReconcileSettled`, `settledInto`/`awaitSettled`) and
  require held.<sid> gone at that moment (the settle deletes it before it reports the session settled). A first cut
  checked at the gate's opening; in row 1 (identity records deleted, marks-reconciled kept) the gate is open from the
  start, so that check failed on the code too (`:436`, 6.56 s); the settle is the right moment.

## Runs (shared tree)
| Test / row | Result (time) |
| --- | --- |
| TestEveryHeldMarkerIsSettledOrSwept, the two CR22 rows (settle-synced) | PASS 11.96 s: 4.40 / 7.56 s |

## Files changed (this turn)
- `scan/marks_restore_held_live_test.go`: the two CR22 rows now wait for the settle (above), and their doc comment.
  A runFast trial on four other rows was reverted (see below). Then (fifth part, after the stage-b rebase): the rows
  `unreadableUnderMarks` (both), `unreadableThroughARepair` and, through `heldThroughARepair` (now returning a func
  that lets the key read), the ended and tombstone variants run their partition on `runPaced` and let the key read
  through `letRead`, which also moves the clock 5 s so the reconcile's next pass, 5 s on once its gate is open, reads
  the held session at once. Everything before the key reads runs at real pace, as the CR21 controls were proven.
- `scan/marks_restore_unreadid_live_test.go`: `runFast` is now `runClock(t, time.Second)`; new `runPaced`
  (`runClock(t, 100*time.Millisecond)`).
- `controls/mm-vcopy-purge-marks-bucket-identity.patch`: re-cut (below).

(controls, continued)
| mm-vcopy-undecodable-answered (re-cut by MmRestoreE) | TestAnUndecodableKeyAppliesNothing, "an undecodable record at the decision of a mark and of an end" | `marks_restore_undecodable_live_test.go:196: a raise over a record that does not decode: fan-out answered the mark ... of ses_undecodable_decision_0 with {... N:2 ... Applied:0x...}` (10.4 s) |
| mm-vcopy-undecodable-reconciled | TestAnUndecodableKeyAppliesNothing, each of its three rows under a new identity, each alone (`-timeout 60s`) | `marks_restore_undecodable_live_test.go:83: ... gave up waiting for the session held in markheld.<sid> ...; last read: {Changed: ...}` (both stores, 45.3 s); `:163` the same (envoy_session_marks alone 45.6 s, envoy_fanout alone 45.2 s) |
| mm-vcopy-cr48-no-purge | TestAnUndecodableKeyAppliesNothing, "a wake-key that cannot be read, the object named" (alone, `-timeout 60s`) | `marks_restore_undecodable_live_test.go:232: ... gave up waiting for wake-key purged and created again ...; last read: {Key:[0 0 ...] FirstWakeOwed:false}` (45.3 s) |

(timing laps, copy, `t.Logf` laps added in the copy only)
- CR71 rows (copy, 05:58 UTC): PASS 21.10 / 17.73 / 15.29 s. "a failed delete made at the next walk": world 9.9 s, gate
  A 10.05, end answered 11.1, crashed 12.6, keep slept 17.6, gate B 17.6, first walk's failed delete 17.7, next walk's
  delete 20.7, cleanup started 20.7 (teardown 0.4 s). "a restart past the keep": world 6.1, end answered 7.9, keep
  slept 13.4, walk released 15.6 (the 2 s look), other answered 17.1. "a takeover past the keep": world 3.5 ... done
  14.1. The 40-49 s of MmRestoreE's run (03:35) came before the rig's teardown change; each row's own steps now take
  about 11 s beside the world's start.
- TestAnUnreadableSessionKeyHoldsOnlyItsSession (copy, 06:00 UTC): "the held session's owner paused before its held
  create" 23.32 s: world 8.4, gate 8.7, marks answered 10.3, restored 10.5, paused at the held create 13.7, reconciled
  16.8 (the 2 s look), record written forward 21.8 (5.0 s after the key read again), done 22.0. "a restored tombstone
  above a later record held through a repair" 24.79 s: world 7.4, activated 8.8, gate under envoy_fanout's change
  11.3, repaired 17.9 (6.6 s), copy rewritten 23.4 (5.4 s after the key read again). The 5 s steps are the reconcile's
  pass wait once its gate is open (`gateCheckEvery`): the held read is due a second on (`r.heldAt`) but the pass
  sleeps 5 s, and a repair's new identity is first read at the next pass. Cut: these rows (and "held under
  envoy_fanout, kept unreadable through a repair", which activates the same way) run their partition on `runFast`
  (the unreadid rows' fake clock, a second each tenth of a second), so a pass comes each half second. Their
  assertions are unchanged.
- TestAHeldSessionsSettlingDerivesEndCAgain "a session held in markheld" (copy): 22.33 s: world 12.3 (the pod's
  load), markheld and gate 16.0, markheld gone 21.0 (3.5 s after the key read again), end (c) 21.8. Own steps 9.5 s;
  left as it is.

(controls, continued)
| mm-vcopy-cr29-no-series | TestAnUnreadableIdentityHoldsTheReconcile, "marks-identity unreadable under a repair" (alone, `-timeout 60s`) | `marks_restore_unreadid_live_test.go:63: ... gave up waiting for the held series to name marks-identity ...; last read: []` (45.5 s) |
| mm-vcopy-cr29-unreadable-as-changed | same row (alone, `-timeout 60s`) | `marks_restore_unreadid_live_test.go:63: ... gave up waiting for the held series to name marks-identity ...; last read: []` (45.8 s): the record read as missing is a change, so nothing holds the reconcile and the series never names the key; the row stops there, before its record checks |
| mm-vcopy-cr30-purge-no-gen | same test, "marks-identity unreadable past the purge" (alone, `-timeout 60s`) | `marks_restore_unreadid_live_test.go:104: ... gave up waiting for partition 0 to purge marks-identity and write it again ...; last read: false` (45.8 s) |
| mm-vcopy-cr30-purge-no-wake | same row (alone, `-timeout 60s`) | `marks_restore_unreadid_live_test.go:122: the owner's lane holds no restore wake naming envoy_session_marks' identity 52e2...` (14.6 s) |
- mm-vcopy-purge-marks-bucket-identity, as MmRestoreE cut it, passed its row (16.19 s): its purge of fanout-identity
  was a KV purge with a sub roll-up on envoy_session_marks, which refuses purges and roll-ups, so the put was refused,
  the error dropped (`continue`), and the record stood (no "purged a key that stayed unreadable" line in the log). The
  control was wrong, not the row. Re-cut, header kept (one clause added): the removal is a STREAM.MSG.DELETE of the
  record's message, as fan-out removes a key of that bucket.
| mm-vcopy-purge-marks-bucket-identity (re-cut) | TestAnUnreadableIdentityHoldsTheReconcile, "fanout-identity unreadable until a repair" | `marks_restore_unreadid_live_test.go:144: past UnreadablePurgeAfter fanout-identity reads "" (found false), want it never removed` (11.3 s) |
| mm-vcopy-gate-no-view-refill | TestTheGateOpeningReadsTheEndsAgain, "the views refilled when the gate opens" | `marks_restore_gate_live_test.go:252: 10s after the gate opened the view is <nil>, want it standing again from the activation read` (14.9 s) |
| mm-vcopy-no-reread-at-gate | same test, its rows "an end put while a repair's gate is shut", "an end before marks-reconciled against a record the repair lost", "an end put while an identity record cannot be read" | `marks_restore_gate_live_test.go:138: 15s on, fan-out has not answered the end key end.theorem-session.ses_gate_end_0` (rows 1 and 2, 43.1 / 29.0 s); `:180: 15s after marks-identity read again the end has not applied` (row 3, 22.9 s) |
| mm-restore-plain-undecodable-no-held (re-cut by MmRestoreE) | TestAPlainRestartGatesNothing, "a listed record and copy that do not decode" (alone, `-timeout 60s`) | `marks_restore_plain_live_test.go:297: ... gave up waiting for held.ses_plain_undecodable_0 ...; last read: false` (46.9 s) |

| mm-vcopy-cr21-gate-before-held (re-proof) | TestAnUnreadableSessionKeyHoldsOnlyItsSession, "a record unreadable under a new identity of envoy_session_marks", on the runFast trial | `marks_restore_held_live_test.go:390: ... gave up waiting for marks-reconciled to name envoy_session_marks' identity ...; last read: {MarksStreamID: ... Generation:2}` (68.7 s) |
| mm-vcopy-cr21-held-not-recreated (re-proof) | same test, "held under envoy_fanout, kept unreadable through a repair of envoy_session_marks", on the runFast trial | `marks_restore_held_live_test.go:201: marks-reconciled names the new identity ... while held.ses_unread_union_0 is absent, want it created again before the gate` (20.0 s) |

- The runFast trial was a mistake and is reverted. On the fast clock, mm-vcopy-cr21-ended-before-gates PASSED its row
  "the held session's owner paused before its held create" (27.33 s). The reason: while the restore has the stream
  down, the reconcile's and partition 0's retry backoffs (1 s doubling up to a minute) grow ten times faster in real
  time. Partition 0 then raised the generation only 10 s after the restore, after the row's 2 s look had ended. So the
  fast clock weakens that row. `runFast` is gone from `marks_restore_held_live_test.go` (back to the real clock, the
  state the earlier proofs used). The two re-proofs above ran on the fast clock. On the real clock, MmRestoreE proved
  both controls before (`:386`, `:199`).

## State at the stop (fourth turn, request budget), 06:20 UTC
- Of the 12 controls the brief listed, 11 fail their named rows. Two of them needed a fix first: cr22 (the row was
  wrong, now fixed) and purge-marks-bucket-identity (the control was wrong, now re-cut). The 12th,
  mm-vcopy-cr21-ended-before-gates, has no valid proof on the current file: its only proof this turn ran on the
  reverted fast clock and passed. Item 1 of "Where to resume" re-proves it.
- Shared tree: `go vet -p 2 -tags natslive ./internal/fanout/scan/` clean. `gofmt -l` prints nothing for
  `marks_restore_held_live_test.go`. The re-cut patch passes `git apply --check`. `ctl2.sh check` over all of
  `controls/` has not run this turn.
- My edits in the shared tree: `scan/marks_restore_held_live_test.go`, the CR22 rows (`settledInto`/`awaitSettled`,
  the held.<sid> check at the settle) and their doc comment only. `controls/mm-vcopy-purge-marks-bucket-identity.patch`
  re-cut. Nothing else.

## Where to resume
1. Re-prove mm-vcopy-cr21-ended-before-gates, -gate-before-held and -held-not-recreated on the real clock, now that
   the file is back. Use `mmrestoreF.Iz4f/ctl2.sh prove <name> '<test>$/^<row>$' 90s`, after copying
   `marks_restore_held_live_test.go` into `repo/`. Expected lines: `:373` or `:376`, `:386`, `:199`.
2. Re-time. Rows near or over 25 s on the real clock: TestAnUnreadableSessionKeyHoldsOnlyItsSession "the held
   session's owner paused before its held create" (23.3 s, copy) and "a restored tombstone above a later record held
   through a repair" (24.8 s, copy). Each has two waits of up to 5 s, one for the repair's new identity and one after
   the key reads again, both the reconcile's pass wait (`gateCheckEvery`). Do not use `runFast`. The plan I was
   starting: a `runPaced` clock beside `runFast` in `marks_restore_unreadid_live_test.go`, a fake clock that moves
   with real time, and a jump `clk.Advance(5 * time.Second)` right after `readable.Store(true)` in
   `unreadableUnderMarks`, `unreadableThroughARepair`, `unreadableEndedThroughARepair` and
   `unreadableTombstoneThroughARepair`. That cuts about 4.5 s per row and leaves the parts the CR21 controls depend
   on, before the key reads, on real pacing. Re-prove the three cr21 controls after. CR71 rows (21.1 / 17.7 / 15.3 s)
   and heldendc row 1 (22.3 s with a 12.3 s world start) are under 25 s in the copy; their own steps are about 11 s and
   9.5 s. The rest of each row is the world's start, 3.5-12.3 s depending on the pod's load.
3. The final by-name run: `mmrestoreF.Iz4f/final.sh 13 14 15 16 17 18 19 20 21 22 23 24 25 26 26p 27 28a 28b 28c`
   (one go test at a time, logs `run-final-<n>.log`). Re-time any row over 25 s. Candidates: TestTheGateOpeningReadsTheEndsAgain
   rows 1-2 (24-25 s under load before), TestTheReconcileWaitsForItsFence CR32 row, TestAFullBucketHoldsOnlyThePartitionsMarkWork
   fence row (23.5 s alone). Do not put the full-bucket row on a fast clock: its 15 s bound and its 3-minute re-wake
   control would no longer hold. Then vet, `gofmt -l`, `ctl2.sh check`.
0. (Before item 1.) Since my stop, Main has moved the shared tree onto the INFRA-8633 stage-b merge (9ce5ccdd). My scratch copy
   `mmrestoreF.Iz4f/repo/` is from before it: refresh it with `ctl2.sh copy`, then re-read each file before editing
   it and run `ctl2.sh check` again, since the controls may no longer apply.

## Fifth part (after the stage-b rebase; `repo/` copied again at the start)
| Control | Row | Failing line (real clock, the file before runPaced) |
| --- | --- | --- |
| mm-vcopy-cr21-ended-before-gates | "the held session's owner paused before its held create" | `marks_restore_held_live_test.go:373: ... gave up waiting for the held session's owner to reach its held create` (68.7 s, `-timeout 90s`) |
| mm-vcopy-cr21-gate-before-held | "a record unreadable under a new identity of envoy_session_marks" | `:386: marks-reconciled names the new identity while held.ses_unread_marks_0 is absent, want it created before the gate` (15.8 s) |
| mm-vcopy-cr21-held-not-recreated | "held under envoy_fanout, kept unreadable through a repair of envoy_session_marks" | `:199: marks-reconciled names the new identity ... while held.ses_unread_union_0 is absent, want it created again before the gate` (17.4 s) |

TestAnUnreadableSessionKeyHoldsOnlyItsSession on `runPaced` with `letRead` (shared tree, by name): PASS 73.65 s, rows
7.73 / 11.47 / 11.99 / 14.12 / 14.48 / 13.85 s (before: 9.3 / 22.7 / 32.2 / 20.6 / 17.3 / 29.8 s). The CR21 controls
on the paced file (copy):
| Control | Failing line (paced) |
| --- | --- |
| mm-vcopy-cr21-ended-before-gates | `marks_restore_held_live_test.go:385: ... gave up waiting for the held session's owner to reach its held create` (68.2 s, `-timeout 90s`) |
| mm-vcopy-cr21-gate-before-held | `:398: marks-reconciled names the new identity while held.ses_unread_marks_0 is absent, want it created before the gate` (15.7 s) |
| mm-vcopy-cr21-held-not-recreated | `:201: marks-reconciled names the new identity ... while held.ses_unread_union_0 is absent, want it created again before the gate` (13.9 s) |

## Final by-name runs (shared tree, one at a time, `-tags natslive -parallel 1 -count=1 -p 2`; logs `run-final-<n>.log`)
| Item: test | Result: total, then each row |
| --- | --- |
| 13 TestTheReconcileWaitsForItsFence | PASS 34.36 s: 19.15 / 15.21 s |
| 14 TestAFullBucketHoldsOnlyThePartitionsMarkWork | PASS 29.38 s: 17.43 / 11.94 s |
| 15 TestTheGateOpeningReadsTheEndsAgain | PASS 78.35 s: 16.65 / 16.46 / 11.31 / 18.23 / 15.70 s |
| 16 TestADeletedRecordDoesNotComeBackAfterARepair | PASS 36.08 s: 13.87 / 9.09 / 13.12 s |
| 17 TestARepairLosesNoAppliedMark | first try: build failed on another worker's half-written file (`marks_put_live_test.go:675:12: undefined: atomic`); run again in the next batch |
| 18 TestAnEnvoyFanoutRestoreWritesARefusedCreateBack | PASS 30.23 s: 18.71 / 11.52 s |
| 19 TestDecisionFourRuleOneAtReconcile | PASS 25.84 s: 10.87 / 14.97 s |
| 20 TestAHeldSessionsSettlingDerivesEndCAgain | PASS 88.10 s: 15.59 / 19.72 / 20.29 / 14.36 / 18.14 s |
| 21 TestAnUnreadableIdentityHoldsTheReconcile | PASS 62.84 s: 16.43 / 22.54 / 23.87 s |
| 24 TestAnUnreadableSessionKeyHoldsOnlyItsSession (after its last edit) | PASS 73.65 s: 7.73 / 11.47 / 11.99 / 14.12 / 14.48 / 13.85 s |
| 17 TestARepairLosesNoAppliedMark (run again) | PASS 54.46 s: 16.07 / 12.11 / 14.09 / 12.19 s |
| 22 TestARepairUnderAKeptConnectionShutsTheGate | PASS 20.42 s |
| 23 TestACrashBetweenHeldDeleteAndMarkheldPurge | PASS 9.20 s |
| 25 TestEveryHeldMarkerIsSettledOrSwept | PASS 78.68 s: 15.18 / 24.33 / 18.69 / 20.48 s (row 2 took 7.56 s alone earlier: the pod's load) |
| 26 TestAnUndecodableKeyAppliesNothing | PASS 132.99 s: 11.61 / 14.53 / 7.88 / 15.38 / 21.79 / 15.85 / 20.36 / **25.59** s. The last row, "a wake-key that cannot be read, the object named", is 0.59 s over 25 s (it took 11.79 s in MmRestoreE's run); to be run again and cut if it stays over |
| 26 (plain-start row) TestAPlainRestartGatesNothing/a_listed_record_and_copy_that_do_not_decode | PASS 16.39 s |
| 27 TestAMissingIdentityRecordCountsAsAChange | PASS 32.78 s: 5.36 / 5.39 / 5.27 / 5.43 / 4.70 / 6.63 s |
| 28 TestACrashBetweenAnEndKeysDeleteAndItsAnsweredPurge | PASS 129.05 s: 9.95 / 17.64 / 9.49 / 13.85 / 14.13 / 13.87 / 15.55 / 15.56 / 19.01 s (CR71 rows are the last three) |
| 28 TestTheEndKeyKeepCountsFromTheAnswer | PASS 36.32 s: 19.92 / 16.40 s |
| 28 TestAnEndedRecordGoesAtTheLaterOfItsClockAndItsKey | PASS 63.95 s: 16.84 / 14.20 / 11.68 / 21.24 s |
| 26 TestAnUndecodableKeyAppliesNothing / "a wake-key that cannot be read, the object named", run again alone | PASS 10.62 s (the 25.59 s was the pod's load: other rows of that run were also two to three times their earlier times; no cut made) |

## Closing state (fifth part). This supersedes the "State at the stop" and "Where to resume" sections above
- Controls: each of the 12 listed controls fails its named row and was then reversed. The three CR21 controls were
  proven again on the paced file. Two fixes were needed: cr22 (the row was wrong) and purge-marks-bucket-identity (the
  control was wrong, re-cut).
- Row times: every row of items 13-28 passed by name in the shared tree at or under 25 s, except "a wake-key that
  cannot be read, the object named" at 25.59 s in the full run; alone it passed in 10.62 s (table above). Each
  top-level test passed.
- `go -C packages/envoy vet -p 2 -tags natslive ./internal/fanout/scan/`: clean. `gofmt -l` on
  `marks_restore_held_live_test.go` and `marks_restore_unreadid_live_test.go`: no output.
- `ctl2.sh check`: `908 patches, 6 do not apply`: end-hook-before-heads-view (`scan/hold.go:260`),
  mm-apply-absence-retry-unchecked (`scan/marks_absence.go:54`), mm-service-hook-after-activation
  (`service/service.go:297`), mm-vmail-retire-absent (`protocol/absence.go:122`), mm-vmail-views-after-tick
  (`scan/partition.go:424`), source-check-unwired (`scan/partition.go:423`). None is a control of items 13-28, and
  none patches a file I changed. The stage-b rebase or other workers' edits moved them; their owners must re-cut them.
- Nothing remains of items 13-28.
