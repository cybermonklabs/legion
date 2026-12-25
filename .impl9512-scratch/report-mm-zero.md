# Report: block mm-restore, partition 0's half and the marks-on object (MmZero) — IN PROGRESS (second turn)

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel (Gazelle is Main's).
Scratch: `/legion/scratch/tmp/impl9512/mmzero.FU2u`: `ctl.sh copy|syncdir|sync|save|make|prove`, a copy of packages/envoy
under `repo/`; `controls_spec.py` + `mkctl.py <name>|all` cut the second turn's controls (each old text must occur once;
the patch is checked with `git apply --check` in the workspace and the copy); `prove.sh <timeout> name=regex...` proves
them one after another. Run every go test with `-timeout` (e.g. 250s): testwait gives up 30 s before the binary's
deadline, so without it a hung wait outlives a `timeout 290` shell kill and prints nothing.

## Second turn so far
- Race row (CR49): defect found and fixed — see the wake-key test row below. Hour-purge row: helper fixed.
- A second defect found by `TestTheRestoreWakeFollowsOnlyANewIdentity`'s CR51 row: the `marks-reconciled` step hook sat
  after the identity records, where a crash leaves no visible change; the step is now the start of `endReconcile` (before
  reconcile-gen ended, the identity records and marks-reconciled), as the copy rules order it.
- A third, by `TestTheRepairReportSumsEachPartitionsCounts`: `bus.Client.ListOwnKeys`/`ListSubjects` map each subject to
  its message COUNT, not its sequence, so `countFlagged` dropped every flagged copy at its second pass (untouched 0) and the
  planted keys' "revision" logged was a count. Now the flagged set is read again by key every `flaggedEvery` (5 s) and at
  the window's close, and planted keys are read for their revisions.
- A fourth, same test: partition 0's own window waited for a gate of the settle's generation, which its reconcile can hand
  before partition 0 raises the generation, so partition 0's window started late; `beginWindow` now takes partition 0's
  gate under the repair's identities of any generation.
- 47 controls cut (all apply to the shared tree and the copy); proving NOT done (only the 7 first-turn ones and the re-cut
  CR27 are proven).
- CR27 control re-cut at Main's request after marks_zero.go moved, header kept; proven again (see the controls table).
- A fifth, from Main/MmRestoreC (run-gatedbg.log): partition 0's `putMarksKey` (reconcile-gen raise, fanout-identity,
  ends-identity) had no bound of its own. Root cause: `bus.Client.requestBound` bounds a ctx with no deadline by the
  client's request wait, 10 s in production, but the test rig's pinned client (`bustest.Answered`) sets that wait to
  the test's give-up, so a put whose answer was lost under a writer hold waited until the test gave up and was never
  tried again. The owner's writes (`commitOwnBatchLocked`) bound each attempt by js's DefaultTimeout; now putMarksKey
  does too (`context.WithTimeout(ctx, l.p.js.Options().DefaultTimeout)`), and the next zeroEvery step reads the key
  again (the restart rule then raises once more). Row `TestTheGenerationIsWrittenInItsOrder/a_raise_whose_answer_is_lost_is_put_again_within_the_store's_request_wait`
  (LoseAnswers on the reconcile-gen put): red on the old code, `marks_zero_gen_live_test.go:139: gave up after 20s waiting
  for marks-reconciled naming the restore's identity after the lost answer; last read: {MarksStreamID:b1ea… FanoutStreamID:958b… Generation:0}`
  (28.94 s); green after the fix: `--- PASS: …/a_raise_whose_answer_is_lost_is_put_again_within_the_store's_request_wait (20.04s)`. Main's second question, a gate recorded under the old generation while the
  raise is outstanding: copy rules v7 "The gate" (line 113) let it stand, uncounted: partition 0 counts a gate only where
  its generation and identities are current, and a gated owner whose gate differs reruns and records again once
  marks-reconciled names g + 1. So the stall, not the gate record, was the defect.
- MmRestoreC's count question (TestDecisionFourRuleOneAtReconcile reads 4 restored-untouched where 3 stand): the cause is
  lag, not a wrong rule (answered to MmRestoreC). `countFlagged` drops a copy whose record is ended, and an end (c)
  writes the copy ended, but `restoredUntouched()` returns the flagged set as last read: whole at the window's start,
  then again only every `flaggedEvery` (5 s of the partition clock), and that test reads 1 s after the last end (c).
  Evidence: in the scratch copy with that test's sleep at 6 s, `--- PASS: TestDecisionFourRuleOneAtReconcile/after_both_identities_change (22.28s)`.
  Fixed (third turn): `repairState.flagged` keeps each flagged copy's record version; MarkStats copies the set
  (`restoredFlagged`, under z.mu) and counts under l.mu only the sessions whose view, where one is held, still holds a
  standing record of that version (`untouchedLocked`). Red first: `TestRestoredUntouchedCountsUntilAnOwnerTouchesIt`'s
  first row now wants the fall within 500 ms of the mark's answer; on the old code `marks_zero_untouched_live_test.go:46:
  gave up after 500ms waiting for the touched record no longer counted once its mark is answered; last read: 2`. After:
  PASS 14.08 / 5.82 s, and MmRestoreC's row unchanged `--- PASS: TestDecisionFourRuleOneAtReconcile/after_both_identities_change (16.29s)`
  (told MmRestoreC).
- Ends-only test: row 2 took 74 s on the real clock. It now steps an ahead clock past the minute identity re-reads.
  Found on the way, reported, and fixed by the owners: MmEnds (applyKeyed dropped an end delivered under a newer ends
  identity than the adapter's; now endRetry) and MmRestore (the adapter was never reopened after an ends-only new
  identity; now dropped with no gate when Identity() != Opened()). MmEnds' regression row added (third turn):
  `…/an_end_the_reader_takes_under_the_new_identity_before_the_adapter_reads_it_is_answered_once_the_adapter_does`
  (CheckEvery 1 s, 3 s wait, then the clock past the adapter's minute); told MmEndsC, which cuts
  `mm-ends-drop-new-identity` against it. Rows: 9.02 / 13.18 / 14.14 s PASS (`ok 36.593s`).
- MmRestore notes that the first write after the adapter's identity re-read can be refused with ErrMarksIdentityChanged
  until its pass reopens the adapter. Partition 0's marks-side writes go on the pinned client directly, not through the
  adapter, so they are not refused that way. Its owner-key writes retry at the next step.

## Interface agreed with MmRestore (Envoy messages)
- `func (p *Partition) restoreWake(ctx, s reconcileSettled) error` (marks_zero.go); `reconcileSettled` {Changed, Before,
  After, Generation, Restored, SettledAt} (marks_restore.go). Every partition's reconcile under a change calls it
  after its last forward write and held creates, before `Owner.RecordGate` (it does so at marks_restore.go:483).
  Partition 0 stores the restore wake there; every partition begins its `marks-repair.<p>` there.
- MmRestore reads identity records, marks-reconciled, reconcile-gen; MmZero writes reconcile-gen, marks-reconciled,
  marks-identity, fanout-identity, both ends-identity, wake-key.
- Holds series: MmRestore's `ReconcileHold`, `reconcileHold`, `reconcileHoldsLocked`, `heldCountLocked`; MmZero adds
  `holdPlantedKey`, `markFamily` (familyOwn/familyPlanted/familyUnknown, used by MmRestore's settleLeft), MarkStats fields.
- MmRestore plants marks-identity, fanout-identity, reconcile-gen {0,ended}, marks-reconciled in `startMarksWorldWith`.
- Asked of MmRestore: on a never-on stack its reconcile still calls restoreWake on a new marks identity (it does:
  `r.changed != ""`).

## Third turn (Main's list)
1. Restored-untouched lag: fixed test-first (see above). PASS 14.08 / 5.82 s; MmRestoreC's row PASS 16.29 s.
2. MmEnds' regression row added and passing (13.18 s); MmEndsC proved `mm-ends-drop-new-identity` against it:
   `marks_zero_ends_live_test.go:172: gave up after 15s waiting for the end key answered once the adapter reads the new identity; last read: false`.
3. Unrun tests, each timed (every row ≤ 25 s):
   - TestTheStandingCountCountsStandingRecordsAlone: the write-back row hung at activation (the planted owner key of
     partition 0 had no checkpoint beside it, so the takeover's read decided nothing: `the read of partition 1's
     checkpoint found none beside its owner key`). It now takes over from a crashed first owner (LivenessAge 3 s), with
     copies of that owner's term: PASS 9.33 s (parent body 17.66 s).
   - TestPartitionZeroCountsOnlyCurrentGates' damage row (CR31): the same planted-owner hang. It now lets partition 1's
     first owner record its gate, crashes it, rewrites its owner key damaged (gate dropped), and activates replica-1:
     PASS 14.00 s (parent body 23.53 s).
   - TestTheRestoreWakeFollowsOnlyANewIdentity: PASS 22.95 / 12.73 / 14.39 / 19.00 / 17.15 / 12.25 s.
   - TestTheRepairReportSumsEachPartitionsCounts: PASS 21.70 / 22.93 / 23.57 s.
   - TestAnEndsOnlyNewIdentityGatesNothing: PASS 9.02 / 13.18 / 14.14 s.
   - TestTheGenerationIsWrittenInItsOrder (whole, 8 rows): PASS 9.86 / 16.81 / 14.31 / 7.62 / 4.16 / 5.31 / 16.02 /
     13.97 s (`ok 88.155s`).
   - Timing varies with the pod's load: in one run of three rows together the CR54 rehearsed row took 30.45 s and
     the failed-read row 25.13 s; alone, and in a later run of the same three, 10.24-15.34 s and 11.71-12.02 s.
4. Controls: two new ones cut (`mm-restore-raise-unbounded`, `mm-restore-untouched-from-last-read`).
   `mm-vmail-count-every-key` was re-cut by me at Main's request, then re-cut again by MmFrontier for its own
   marks_stats.go lines; it is MmFrontier's to prove now (told it).
   First batch proof of all 55 (scratch copy, one go test at a time, `prove-all.log`): each failed its row except
   these, each now fixed:
   - `mm-vcopy-cr54-answered-before-turnon`: the row put its end on the undecodable record's session, which nothing
     answers anyway; the end is now another session's.
   - `mm-vcopy-cr64-branch-with-object`: the row's wake-key, created at start, kept the branch shut either way; the
     row now purges wake-key after deleting envoy_session_marks (the guard having answered first), as "an empty
     envoy_fanout after a held restore".
   - `mm-vcopy-decide-on-failed-read`: the reconcile's gate (no marks-reconciled) held the mark either way; the row
     now starts reconciled.
   - `mm-vcopy-off-behind-section6`: MarksOn still answered off ahead of section 6; the control now holds in MarksOn
     too.
   - `mm-vcopy-cr55-apply-before-wake-key`: the apply needs wake-key's bytes; the control now also reads a missing
     wake-key as the process key.
   - `mm-vmail-off-behind-hold`: did not apply in the copy (someone re-cut it for `noteMarkState` in MarksOn); spec
     updated to that text.
   - `mm-vcopy-series-flat`, `mm-restore-untouched-from-last-read`, `mm-vcopy-cr56-empty-waits-for-wake`: the patch
     left an unused variable (build failed); fixed.
   The changed rows pass on the real code: 9.58 / 15.34 / 11.71 s.
   Second batch (`prove-2.log`, after `ctl.sh copy` and `mkctl.py all`): now failing their rows as they must:
   cr54-wake-key/count/markheld, cr64-branch-with-object (`marks_zero_buckets_live_test.go:125: … last read:
   {Reason:the mark stores do not exist}`), stop-/checkpoint-on-failed-read, series-flat and
   untouched-from-last-read (`marks_zero_untouched_live_test.go:46: … last read: 2`), off-behind-section6
   (`marks_step_live_test.go:246: … gave up waiting for fan-out's answer`), cr55-apply-before-wake-key
   (`marks_step_live_test.go:264: before partition 0 has created wake-key: fan-out answered the mark …`).
   Third batch (`prove-3.log`, after `ctl.sh copy` and `mkctl.py all`), each failing its row now:
   - `mm-vcopy-decide-on-failed-read` (patch also reads a failed read as familyOwn and a missing wake-key as the
     process key): `marks_zero_failedread_live_test.go:31: … gave up waiting for partition 0's planted_key naming the
     failed marks-on read`.
   - `mm-vcopy-cr56-empty-waits-for-wake` (patch begins no window with no wake-key): `marks_zero_repair_live_test.go:202:
     … gave up waiting for marks-repair.0 naming …, closed false`.
   - `mm-vcopy-cr51-ends-identity-before-wake`: `marks_zero_restorewake_live_test.go:182: at the ends-identity records
     the owner's lane holds the restore wakes [], want the new identity's … stored first`.
   - `mm-vcopy-gate-on-ends`, `mm-vcopy-reconcile-on-ends`: `marks_zero_ends_live_test.go:83: a reconcile or a gate on a
     new identity of envoy_session_ends alone: [envoy_fanout/marks-reconciled]` (and `[… reconcile-gen …]`).
   - `mm-vcopy-cr52-answer-before-purge`: `marks_zero_ends_live_test.go:113: … gave up waiting for both ends-identity
     records naming the new identity`.
   - `mm-restore-raise-unbounded`: `marks_zero_gen_live_test.go:139: gave up after 20s waiting for marks-reconciled
     naming the restore's identity after the lost answer; last read: {… Generation:0}`.
   - `mm-restore-restore-wake-no-id`: `ids_live_test.go:493: the restore wake carries Nats-Msg-Id [], want
     envoy-fanout:marks_restored:…`.
   - `mm-vmail-off-behind-hold`: in the undeclared row the gate's hold is section 6's (wake-key planted under none)
     as well as the reconcile's, so the patch now puts both ahead of the off answer, in MarksOn and in stepMark;
     row `an_undeclared_owner_under_the_gate` (it waits for MarksOn to answer held): `marks_step_live_test.go:255: …
     gave up waiting for fan-out's answer to the mark …`.
   `mm-vcopy-cr54-answered-before-turnon`, diagnosed (third turn, last stop) with scratch-only logs in the ends step
   under the patch: the ends step starts at once and its gate answers held ({Full:false}, the reconcile's gate) until
   the repair's settle reopens it, about 2 s after the restore lands; the end reader opens then. The row's 2 s
   `requireNever` began before that and ended before the answer, so the row passed with nothing exercised. Not a
   code defect: on the real code the end waits under section 6's hold (wake-key missing, object absent), as CR54
   wants. Row fixed: the "no mark-work key before the turn-on" window is now 5 s from the repair's planted_key,
   and the row then turns marks on (the object reads present) and waits for the end key put before the turn-on to
   be answered, so the end is read once marks turn on, as the copy rules' CR54 text says. Real code: PASS 15.99 s.
   On that run one WARN came from the answered-key write after the turn-on: `the owner could not write an end's
   answered key; the end is answered again at its next reset … a conditional write failed while its condition
   held, or its co…`. That is the owner's write path (MmEnds' end, the owner's batch), retried by design. Not
   chased further.
   The four CR54 controls against the changed row (`prove-4.log`, scratch copy), each failing:
   `mm-vcopy-cr54-answered-before-turnon`: `marks_zero_neveron_live_test.go:151: a mark-work key written before the
   turn-on: [answered.theorem-session.ses_ended_0]`; `…-wake-key-before-turnon`: `:130: envoy_fanout's mark-work keys
   are [markcopy.ses_planted_0 wake-key] …`; `…-count-before-turnon`: `:130: … [markcopy.ses_planted_0
   marks-repair.0] …`; `…-markheld-before-turnon`: `:148: … gave up waiting for planted_key naming the undecodable
   record …; last read: [mark.ses_undecodable_0 markheld.ses_un…]`. Every control of mine now fails its row.
   Timings after this (pod still loaded): `TestRefusedOffComesAheadOfEveryHold` all 9 rows PASS, every row ≤ 25 s:
   23.20 / 18.15 / 24.08 / 20.70 / 19.99 / 20.48 / 12.61 / 8.39 / 9.04 s. `TestNoGateOnANeverOnStack` all 7 rows
   PASS: 9.86 / 25.90 / 7.05 / 11.17 / 4.79 / 6.43 / 13.89 s. The rehearsed row (with its 5 s window, the turn-on
   and the end's answer) took 15.99 s alone earlier and 25.90 s in this loaded run, 0.9 s over the limit; the
   other rows ran about twice their earlier times in the same run.
5. MmRestoreE's defect report (CR52): a missing ends-identity record beside an equal one was never written again, so
   no end was answered. endsRule now writes it (writeEndsIdentities, skipping the equal record), with no wake and no
   purge. MmRestoreE's row `TestAMissingIdentityRecordCountsAsAChange/envoy_fanout's_ends-identity_missing_beside_an_equal_one`
   failed before (its 227 s run) and passes now (10.24 s). Told MmRestoreE.
6. The restore wake as a write kind (Main's addition), test first: `fanouttest.WriteKinds` gains "restore wake"
   (closed list and its doc). Red: `ids_live_test.go:457: the write kind "restore wake" has no row naming its id form
   and its condition`. `scan.StoreRestoreWake(ctx, js, key, owner, bucket, identity)` (marks_zero.go) now stores one
   owner's restore wake, and `storeRestoreWake` calls it for each owner lane. The inventory's row (store/ids_live_test.go)
   stores one through it and wants the lane id `marks.RestoreWakeID` and no condition. Green:
   `--- PASS: TestEveryFanoutWriteKindHasItsIdFormAndCondition/restore_wake`, `ok … store 11.156s`. Control
   `mm-restore-restore-wake-no-id` (the wake stored with no Nats-Msg-Id) cut; proving in prove-3.log.
7. `TestRefusedOffComesAheadOfEveryHold`, whole, after the undeclared row's change: all 9 rows PASS, but under the
   pod's load at that moment: 17.81 / 16.31 / 24.51 / 25.69 / 19.80 / 28.59 / 19.11 / 25.68 / 22.56 s (the same rows
   took 4.2-15.1 s in earlier runs). Three rows over 25 s in this run; to be re-timed when the pod is quieter.


## State at the last stop (third turn)
1. Every control of mine fails its row (CR54 answered included, after the row fix above).
2. `TestRefusedOffComesAheadOfEveryHold`: every row ≤ 25 s in the last run. Open: the CR54 rehearsed row of
   `TestNoGateOnANeverOnStack` took 25.90 s under load (15.99 s alone); shortening its 5 s window would risk the
   control's answer landing after it.
3. `go vet -p 2 -tags natslive ./internal/fanout/...` exit 0 (whole set); `go vet` on scan again after the CR54
   row change: clean; `gofmt -l` on my files: nothing; `git apply --check` over controls/: `patches=873 failing=0`;
   the write-kind fast loop `TestEveryFanoutWriteKindHasItsIdFormAndCondition`: `ok … store 11.156s`, the restore
   wake row included.
4. MmFrontier reported `mm-vmail-off-behind-hold` passing its row twice in its copy. Cause: its prove.sh applies
   the patch file from its own copy's controls/, synced ~04:50Z, before I re-cut the patch (cmp: differs from line
   11; the copy's text lacks the `markState(p.running) != GateAnswer(Held{})` terms). On a fresh sync of the shared
   tree the shared patch fails the row twice: `marks_step_live_test.go:255: testwait: …/an_undeclared_owner_under_the_gate:
   gave up waiting for fan-out's answer to the mark … of ses_off_0` (57.38 s, 56.69 s). Told MmFrontier, which
   reproduced the failure with the shared patch file and records it in report-mm-frontier.md; nothing open.

## Files changed
- Third turn, outside scan: `fanouttest/writekinds.go` ("restore wake" in `WriteKinds` and its doc) and
  `store/ids_live_test.go` (the restore wake's row and the test's doc), both at Main's request; `scan/marks_zero.go`
  gains the exported `StoreRestoreWake`.
- `internal/fanout/marksobject/marksobject.go` (new): `State` (None/Present/Absent), `SettingNone`, `AbsentEvery`,
  `ErrNoSetting`, `Setting`, `ParseSetting`, `Reader` (`New(setting, opts...)`, `Pace(clock, rewake)`, `Read`, `None`,
  `Series`, `Close`).
- `internal/fanout/marksobject/marksobject_test.go` (new): `TestTheMarksOnObjectReadRule`.
- `scan/marks_zero.go` (new, ~1560 lines): `startZero` (partition 0's loop + every partition's repair loop, any setting),
  `zeroObserve`/`zeroStep`, `judge`/`plantedFanoutKeys`/`notePlanted` (planted keys, never-on test, stale-none gate),
  `settleBeforeBuckets`, `settleNeverOn`, `shutGate`, `createGeneration`/`endGeneration`/`putMarksKey` (direct pinned
  writes to envoy_session_marks, not through the adapter, whose identity/generation check refuses writes after the raise),
  `ensureWakeKey`/`anyMark`/`createWakeKey`/`payFirstWake`/`storeRestoreWake`, `reconcileStep`/`raiseGeneration`/
  `endReconcile`/`gatesCurrent`/`gateCurrent`, `endsRule`/`purgeEarlierAnswered`/`writeEndsIdentities`,
  `purgeUnreadable` (marks-identity, envoy_fanout ends-identity, wake-key after `UnreadablePurgeAfter`; marks-identity
  purge raises the generation), `restoreWake`, `flagStandsIn`, `objectPresent`, `markFamily`, `markState` (MarksOn's
  section 6 answer), repair report (`repairStep`, `readRepairWindow`, `beginWindow`, `countFlagged`,
  `restoredFlagged`, `untouchedLocked`, `closeWindow`, `sumRepair`), `MarksObject`, `holdPlantedKey`,
  `DefaultUnreadablePurgeAfter`; `putMarksKey` bounds each put by js's DefaultTimeout.
- `scan/marks_loop.go` (my lines): `MarksLoopConfig.MarksOnObject`, `UnreadablePurgeAfter`, `RestoredRecordWindow`,
  `RepairReportPoll`; `marksLoop.zero`; `MarksGate` doc and `MarksOn` body: `markState` in place of the markStore/wakeKey
  reads (MmRestore's `gateHeld` follows it).
- `scan/owed.go` (my lines): `MarksHooks.AtZeroStep`.
- `scan/partition.go` (one line): `p.marks.startZero()` after `startReconcile()` in `Acquisition.Activate` (before
  `HoldDamaged`).
- `scan/marks_stats.go` (my lines): `MarkStats.ReconcileHeld`, `Held`, `RestoredUntouched` (+ doc); `MarkStats` takes
  `restoredFlagged()` before l.mu and counts `untouchedLocked(flagged)` under it.
- Tests (natslive, scan): `marks_zero_rig_live_test.go` (helpers: object stand-in, zeroWorld, key reads, keyWatch,
  `start` with crash, `requireNever`), `marks_zero_gen_live_test.go`, `marks_zero_gates_live_test.go`,
  `marks_zero_neveron_live_test.go`, `marks_zero_buckets_live_test.go`, `marks_zero_wakekey_live_test.go`,
  `marks_zero_failedread_live_test.go`, `marks_zero_restorewake_live_test.go`, `marks_zero_planted_live_test.go`.
- Controls (new, under `controls/`): the eight listed below.

## Tests (pod, `-tags natslive -parallel 1 -count=1`, by name)
| Test | State |
| --- | --- |
| TestTheMarksOnObjectReadRule (marksobject, no tag) | PASS (0.00 s), 6 rows; written after the code, red through its 2 controls |
| TestTheGenerationIsWrittenInItsOrder (7 rows) | PASS, rows 5.91/4.65/13.32/7.31/4.86/9.53/4.99 s (`ok 50.651s`); red through 5 controls |
| TestNoGateOnANeverOnStack (7 rows) | PASS every row (5.62/4.19/7.63/5.34 s, then 4.38/4.69/4.51 s after a copy-encoding fix); controls NOT yet written |
| TestBeforeTheBucketsMarksAreRefusedOff (5 rows) | PASS 7.78/5.65/11.25/4.58/5.08 s (`ok 34.444s`, scratch copy); controls NOT yet written; the "absence retirements and wakes go on" clause is not asserted |
| TestPartitionZeroCountsOnlyCurrentGates | PASS 19.73 s (stale-gate rows, carried gate, restart of partition 0 inside the reconcile); a row of a partition held for damage added (CR31), not yet run; the CR31 takeover-with-a-held-session part not written (MmRestore's settle-by-stored-change, covered by its own tests) |
| TestEachWakeKeyCreateStoresTheRestoreWake (6 rows) | PASS (`ok 42.799s`): 4.75 / 11.03 / 7.82 / 4.36 / 4.81 / 9.99 s. The race row (CR49) found a defect: the deposed owner's activation reconcile called restoreWake after its takeover and stored a marks restore wake under the stored key, beside the flag's wake (old-code failing line: `marks_zero_wakekey_live_test.go:201: a second restore wake after the deposed owner's refused create: restore wake envoy-fanout:marks_restored:001e…353d beside envoy-fanout:marks_restored:51d4…3baf (the stored key's marks wake is envoy-fanout:marks_restored:001e…353d; lane [51d4… 001e…], the deposed owner's publishes [001e…] …`). Fix: `storeRestoreWake` reads the owner key and stores nothing where it no longer holds the owner's revision. The hour-purge row's helper `zeroWorld.wakeKey` now reads an undecodable value as absent. |
| TestAFailedMarksOnReadHoldsOnlyMarkActs (2 rows) | PASS 11.25 / 4.64 s |
| TestTheRestoreWakeFollowsOnlyANewIdentity (6 rows) | PASS (`ok 64.436s`): 14.33 / 12.80 / 7.58 / 12.70 / 8.86 / 8.00 s, after the CR51 fix; the plain-restart check now also records the restarted owner's publishes (not yet rerun) |
| TestAPlantedKeyIsNeverTakenAsAMark (7 rows) | PASS (`ok 57.101s`): 7.15 / 9.30 / 4.89 / 10.84 / 6.74 / 9.92 / 8.18 s |
| TestTheRepairReportSumsEachPartitionsCounts (3 runs) | PASS (`ok 75.801s`): 26.65 / 35.27 / 13.80 s — the first two above 25 s; negative waits shortened since, to be re-timed |
| TestRestoredUntouchedCountsUntilAnOwnerTouchesIt (2 rows) | PASS 18.10 / 13.43 s |
| TestAnEndsOnlyNewIdentityGatesNothing (2 rows: no reconcile/gate + wake; earlier-identity answered keys purged before records and answer, the key at its end_seq answered) | running; CR52 third and fourth runs not written |
| TestRefusedOffComesAheadOfEveryHold, mm-restore rows | PASS: 5 rows under the gate (stale none) and the failed marks-on read 4.35 / 4.27 / 4.16 / 5.63 / 4.43 s; CR55 row 15.09 s |
| TestTheStandingCountCountsStandingRecordsAlone, write-back row | written, not yet run |

## Controls (proven in the scratch copy, reversed; each also `git apply --check`s on the shared tree)
| Control | Test (row) | Failing line |
| --- | --- | --- |
| mm-vcopy-cr64-none-as-failed | TestTheMarksOnObjectReadRule/none | `marksobject_test.go:134: the setting none reads State(0), marksobject: ENVOY_MARKS_ON_OBJECT is empty or missing; want none, never a failed read` |
| mm-restore-object-error-as-present (beyond the Verification's: "a reader that takes any error as present") | TestTheMarksOnObjectReadRule/403_is_an_error | `marksobject_test.go:118: a 403 reads present, <nil>; want an error, neither present nor absent` |
| mm-vcopy-cr26-no-gen-create | TestTheGenerationIsWrittenInItsOrder/a_bucket_with_no_reconcile-gen_gets_generation_0_first | `marks_zero_gen_live_test.go:46: reconcile-gen is {Generation:0 Ended:false} (found false), want generation 0 with ended true` |
| mm-vcopy-cr27-reconciled-before-gen (re-cut in the second turn, header kept, after marks_zero.go moved) | …/a_restore's_generation_is_raised,_gated_and_ended_in_order | first cut: `marks_zero_gen_live_test.go:124: the generation's writes landed as [reconciled-unnamed gen-open gate gen-ended reconciled-named], want […]`; re-cut: `marks_zero_gen_live_test.go:102: … gave up waiting for marks-reconciled naming the restore's identity and g + 1 …; last read: {MarksStreamID: FanoutStreamID:7621… Generation:2}` (with marks-reconciled raised first the generation never matches it, so partition 0 raises again and the reconcile never ends) |
| mm-vcopy-cr28-settle-other-gen | …/the_never-on_settle_names_the_generation_reconcile-gen_holds,_ended_first | `marks_zero_gen_live_test.go:64: … gave up waiting for marks-reconciled naming the held generation 3 …; last read: {… Generation:4}` |
| mm-vcopy-cr28-ended-left-false | same row | `marks_zero_gen_live_test.go:66: reconcile-gen is {Generation:3 Ended:false} after the never-on settle, want generation 3 with ended true` |
| mm-vcopy-cr25-gen-by-wake-key | …/an_emptied_envoy_fanout_beside_a_held_session_raises_the_generation | `marks_zero_gen_live_test.go:139: … gave up waiting for reconcile-gen raised above 0 …; last read: {Generation:0 Ended:true}` |

Not yet written (planned patch for each in my notes below): mm-restore-neveron-skips-held, mm-restore-neveron-skips-wake-key,
mm-vcopy-cr57-wait-old-owner, mm-vcopy-cr54-{wake-key,count,markheld,answered}-before-turnon, mm-vcopy-cr62-gate-on-missing-bucket,
mm-vcopy-cr64-branch-with-object, mm-vcopy-cr65-no-reconciled, mm-vcopy-{stop,checkpoint,decide}-on-failed-read,
mm-vcopy-cr45-clear-before-wake, mm-vcopy-cr46-recreate-no-flag, mm-vcopy-cr49-own-key-after-refusal,
mm-vcopy-wake-at-restart, mm-vcopy-cr46-ignore-restored-flag, mm-vcopy-cr51-{reconciled,ends-identity}-before-wake,
mm-vcopy-cr53-no-wake-marks-alone, mm-vcopy-cr47-wake-under-none, mm-vcopy-cr48-purge-under-none, mm-vcopy-cr58-{planted-copy-forward,planted-creates-wake-key},
mm-vcopy-cr59-gate-on-planted, mm-vcopy-cr60-stale-none-no-gate, mm-vcopy-cr61-purge-under-none, mm-vcopy-cr63-real-as-planted,
mm-restore-count-carried-gate ("a count that takes a carried gate"), mm-vcopy-cr31-damage-no-gate, the CR56 controls
(off-skips-reconcile/wake/counts, poll-per-rewake, close-at-takeover, restart-window, empty-waits-for-wake,
repair-before-windows-close), mm-vcopy-series-flat, mm-vcopy-gate-on-ends, mm-vcopy-reconcile-on-ends,
mm-vcopy-cr52-{answer-before-purge,delete-by-last-walk,timer-identity-only}, mm-vmail-off-behind-hold,
mm-vcopy-off-behind-section6, mm-vmail-undeclared-behind-gate, mm-vcopy-cr55-{stop-at-mark,apply-before-wake-key}.

Planned control patches (so a resumed run can cut them fast):
- neveron-skips-held: judge's `heldKeys` always false → held row. neveron-skips-wake-key: drop judge's own-wake early
  return and `!own` in zeroStep's never-on case → wake-key row. cr57: settleNeverOn waits for `gatesCurrent` → first row.
- cr54-wake-key: ensureWakeKey ignores the object; cr54-count: restoreWake begins repair without `objectPresent`;
  cr54-markheld: markFamily always familyOwn; cr54-answered: markState On while wake-key absent + endsReady uses
  processKey (the row now puts a real owner end via `putOwnerEnd`).
- cr62: judge sets holdGate whenever a planted wake-key is listed → row "planted wake-key and copy … ends missing";
  cr64-branch-with-object: beforeBuckets drops the Present check; cr65: settleBeforeBuckets writes no marks-reconciled.
- failed-read: decide = markState On on a failed read; stop/checkpoint = early return in the partition's copy store /
  commit while `objectState` errs and wake-key does not read.
- cr45: payFirstWake clears before storing; cr46-recreate-no-flag: after the wake-key purge, create it without the flag;
  cr49: createWakeKey uses its own drawn key after ErrSubjectExists.
- wake-at-restart: payFirstWake as if the flag were always set; cr46-ignore-restored-flag: pay only right after own create;
  cr51-reconciled-before-wake: marks wake moved after marks-reconciled; cr51-ends-identity-before-wake: endsRule writes
  records before the wake; cr53: no marks wake when Changed == marks.
- cr47: payFirstWake under none; cr48: keepWake false; cr58-forward: markFamily always own; cr58-wake-key: ensureWakeKey
  ignores none; cr59: holdGate on any planted key; cr60: no holdGate for decodable mark.* under none; cr61: purge planted
  answered keys in judge; cr63: familyOf treats Present as planted and ensureWakeKey asks familyOf.
- count-carried-gate: gateCurrent drops `g.Term == owner.Term`.

## Checks
- `go -C packages/envoy vet -tags natslive ./internal/fanout/scan/ ./internal/fanout/marksobject/`: clean at my last
  runs (the whole `./internal/fanout/...` vet not run at the end; other workers' in-progress files broke the build twice
  for a minute each).
- `gofmt -l` on my files: clean at the last check.
- Fast loop `TestEveryFanoutWriteKindHasItsIdFormAndCondition`: not run; I added no write kind to
  `fanouttest/writekinds.go` (the restore wake, wake-key, marks-reconciled, reconcile-gen, identity and repair writes may
  need kinds there — not checked).
- `git apply --check` over all of `controls/`: not run; each of my 7 patches applies.
- Existing tests reached by my MarksOn/startZero change, run after it: TestAnAnswerWithNoWakeKeyUsesTheProcessKey,
  TestApplyMarkAnswersEachContextsPositions → `ok … 14.845s`. Nothing broader.

## Decisions and readings
1. `marksobject.New` keeps the block's signature; a setting that does not parse gives a Reader whose every read fails
   (an empty/missing setting is a failed read, never none); clock and re-wake interval via `Reader.Pace`; `None()` added
   so fan-out never reads Cloud Storage to learn the setting is none. A failed read is not cached. `MarksOnObject` nil is
   a failed read.
2. Partition 0's writes to envoy_session_marks (reconcile-gen, fanout-identity, ends-identity) go directly on the pinned
   client with `bus.CreateIfAbsent`/`PublishIfLastSubjectSequence`, since the adapter refuses writes once reconcile-gen
   moves and needs both buckets.
3. A partition's repair window starts when it reads partition 0's owner key with a gate current for the repair's
   identities and generation (partition 0 records it only after storing the restore wake) — this is the "restore-wake
   read"; with no wake-key it is `SettledAt`. A window already stored for the same identity is kept (takeover, rerun).
4. `flagStandsIn`: where no marks-identity was recorded (first start, empty start of envoy_fanout) and wake-key owes, or
   this process paid, its first wake, that wake stands for the marks wake, unless partition 0 itself purged
   marks-identity (the purge path owes the marks wake). Needed for "exactly one wake" (CR46) and the first create.
5. A decodable mark.* with wake-key absent and the object absent (not only under none) holds the gate with planted_key,
   as a stale none does. A planted wake-key under none with nothing real settles like a never-on stack (no gate,
   four identity records, marks-reconciled), per copy rules "Planted keys".
6. While the marks-on read fails and wake-key does not read, partition 0 writes no marks-reconciled and acts on no
   mark-family key; it does not rewrite an existing marks-reconciled.
7. Before the buckets exist, wake-key is never created (even with the object present).
8. Several tests exceed 25 s in total though each row is under 25 s (generation test 50 s); split if the budget counts
   whole tests.

## Where to resume (in order)
1. The restored-untouched lag fix above; then run TestDecisionFourRuleOneAtReconcile and
   TestRestoredUntouchedCountsUntilAnOwnerTouchesIt.
2. MmEnds' regression row: a third row of TestAnEndsOnlyNewIdentityGatesNothing, "an end the reader takes under the new
   identity before the adapter reads it is answered once the adapter does" (row 2's ahead clock +
   `EndReaderHooks.CheckEvery = time.Second`; after both ends-identity records, wait ~3 s, then step the clock past the
   minute). Tell MmEnds the row's name.
3. Run once green, one at a time: TestPartitionZeroCountsOnlyCurrentGates (its new damage row is not yet run),
   TestTheStandingCountCountsStandingRecordsAlone (write-back row not yet run), TestTheRestoreWakeFollowsOnlyANewIdentity
   (plain-restart check changed), TestTheRepairReportSumsEachPartitionsCounts (re-time after the shorter waits: runs were
   26.65 / 35.27 s, above 25 s), the whole TestTheGenerationIsWrittenInItsOrder.
4. Re-cut every control (`ctl.sh syncdir`, `python3 mkctl.py all`), since marks_zero.go moved again (putMarksKey), and
   prove each with `prove.sh 75s name=regex` (100s for the repair rows), using the row regexes in this report. Add
   controls for the new rows: the lost raise (drop the putMarksKey timeout) and the restored-untouched lag.
5. Final: vet `./internal/fanout/...`, gofmt, `git apply --check` over all controls/, the write-kind fast loop.
