# Waiting edits are restored one after the other (INFRA-7364): results of 2 January

Repair: 0640c7d120a9268508d0e19a4d84c0172f825a87 on 22fdb3696a7a26d1d81387593abbfb2dacf44ac5.
job4.txt is the command that ran on it. All of its controls are red, and the whole docs package and the document API tests are green.

```
		t.Logf("TIME rows=%d opening=%v", rows, opened)
HEAD 0640c7d120a9268508d0e19a4d84c0172f825a87
VET green
RUN lands green, want green
--- PASS: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive (4.38s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive/after_a_compaction_false (2.09s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive/after_a_compaction_true (2.29s)
--- PASS: TestWaitingEditsOfSeveralPartsLandAtAnOpening (4.32s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandAtAnOpening/rows_of_the_first_edit_1 (2.01s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandAtAnOpening/rows_of_the_first_edit_2 (2.30s)
--- PASS: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive (4.34s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive/after_a_compaction_false (2.05s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive/after_a_compaction_true (2.30s)
--- PASS: TestWaitingEditsOfSeveralPartsLandAtAnOpening (4.43s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandAtAnOpening/rows_of_the_first_edit_1 (2.05s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandAtAnOpening/rows_of_the_first_edit_2 (2.38s)
RUN paste green, want green
--- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether (0.00s)
    --- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether/a_stored_copy (0.53s)
    --- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether/an_opening (1.03s)
    --- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether/a_process_whose_room_was_open (1.05s)
--- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether (0.00s)
    --- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether/a_stored_copy (0.50s)
    --- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether/an_opening (0.88s)
    --- PASS: TestAWaitingPasteAndItsReplacementAreJudgedTogether/a_process_whose_room_was_open (0.97s)
RUN joins green, want green
--- PASS: TestACopyJoinsDeletedTextOnlyWhereItStillHoldsTooManyItems (0.00s)
--- PASS: TestACopyJoinsDeletedTextOnlyWhereItStillHoldsTooManyItems (0.00s)
RUN first-part-only red, want red
--- FAIL: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive (3.11s)
    --- FAIL: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive/after_a_compaction_false (0.84s)
    --- PASS: TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive/after_a_compaction_true (2.28s)
--- FAIL: TestWaitingEditsOfSeveralPartsLandAtAnOpening (2.20s)
    --- FAIL: TestWaitingEditsOfSeveralPartsLandAtAnOpening/rows_of_the_first_edit_1 (0.97s)
    --- FAIL: TestWaitingEditsOfSeveralPartsLandAtAnOpening/rows_of_the_first_edit_2 (1.22s)
RUN no-hold red, want red
--- FAIL: TestAWaitingPasteAndItsReplacementAreJudgedTogether (0.00s)
    --- FAIL: TestAWaitingPasteAndItsReplacementAreJudgedTogether/a_stored_copy (0.49s)
    --- FAIL: TestAWaitingPasteAndItsReplacementAreJudgedTogether/an_opening (0.88s)
    --- FAIL: TestAWaitingPasteAndItsReplacementAreJudgedTogether/a_process_whose_room_was_open (0.95s)
RUN joins-always red, want red
--- FAIL: TestACopyJoinsDeletedTextOnlyWhereItStillHoldsTooManyItems (0.00s)
RUN time-held green, want green
      1     zz_time_test.go:43: TIME rows=1 opening=347.284273ms
      1     zz_time_test.go:43: TIME rows=4 opening=2.255912735s
      1     zz_time_test.go:43: TIME rows=8 opening=7.392890812s
--- PASS: TestTimeOfReadyParts (12.63s)
RUN time-not-held green, want green
      1     zz_time_test.go:43: TIME rows=1 opening=380.316322ms
      1     zz_time_test.go:43: TIME rows=4 opening=1.46226683s
      1     zz_time_test.go:43: TIME rows=8 opening=2.798041607s
--- PASS: TestTimeOfReadyParts (6.13s)
RUN docs green, want green
RUN api-documents green, want green
JUDGED done, bad=0
```
