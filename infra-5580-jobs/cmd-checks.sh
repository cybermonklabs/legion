set +e
cd packages/daemon || exit 2
fails=0
run() { local id=$1 to=$2 pat=$3; shift 3
  echo "=== LIST $id $*"; local listed; listed=$(go test -list "$pat" "$@" 2>&1); echo "$listed" | grep -v -E "^(ok|\?) " 
  echo "=== RUN $id -timeout $to $* -run $pat"
  go test -v -count=1 -timeout "$to" "$@" -run "$pat" 2>&1 | grep -E -- "^(=== RUN|--- (PASS|FAIL|SKIP)|PASS$|FAIL|ok |panic:)|_test\.go:[0-9]+:"
  local rc=${PIPESTATUS[0]}; echo "=== EXIT $id $rc"; ((rc == 0)) || fails=$((fails + 1)); }
run c-merge-no-close 10m '^(TestAMergeInMergingDoesNotCloseWhileACheckHasNoPass|TestAMergeInRetroWaitsWhenTheIssueReachesMerging)$' ./internal/workflow
run c-doors 10m '^(TestEachDoorToDone|TestAChildThatClosesOnItsChecksIsSuspendedOnce)$' ./internal/workflow
run c-close-on-checks 10m '^TestCloseWaitOfEachCase$' ./internal/record
run c-close-on-checks 10m '^(TestAReadOfAllPassesClosesTheIssue|TestAMergeWithNothingToWaitForClosesAtTheRead)$' ./internal/workflow
run c-newest-merge 10m '^(TestAReadThatNamesAnEarlierMergeDecidesNothing|TestAProductionCheckOfAnEarlierMergeDecidesNothing)$' ./internal/workflow
run c-before-merge-next-head 10m '^TestCloseWaitOfEachCase$' ./internal/record
run c-after-not-run 10m '^(TestALateResultAfterNotRunOpensOneLookAndCloses|TestNoTimerOpensALookAfterNotRun|TestTheLookAReadOpensAfterNotRunIsOpenedOnce)$' ./internal/workflow
run c-no-checks 10m '^TestCloseWaitOfEachCase$' ./internal/record
run c-children-read 10m '^TestTheCloseReadsTheChildrenFromDispatch$' ./internal/workflow
run c-child 10m '^(TestAChildsNextChangeUnderAnAcceptedParentIsNotHeld|TestAChildInVerifyingHoldsTheCloseAndNotTheSignOff|TestTheCloseWaitsForAFiledChildInBacklog|TestAHeldChildStartsAtItsRootsMerge|TestTheEchoOfANextChangesTodoReentersNothing)$' ./internal/workflow ./internal/record
run c-events 10m '^TestEachEventJudgesTheCloseAgain$' ./internal/workflow
run c-fail-opens-change 10m '^(TestAComputedFailStartsTheNextChangeOfAChild|TestAComputedFailStartsTheNextChangeOfARoot|TestAProductionCheckFailStartsTheNextChange)$' ./internal/workflow
run c-fail-opens-change 10m '^(TestAChangeGenerationKeepsTheGate|TestTheBranchRowOfANextChangeCarriesFrom)$' ./internal/record
run c-defect-call 10m '^(TestReportDefectAnswersEachCase|TestWithdrawDefectAnswersEachCase)$' ./internal/api
run c-defect-call 10m '^(TestADefectReportedInTheRetroStartsNothingBeforeTheMerge|TestAReturnCarriesTheDefectsOfItsGeneration|TestTheMergersCompletionLandsBeforeTheNextChange)$' ./internal/workflow
run c-outside-cause 10m '^(TestAChangeWithNoPullRequestEndsWhenItsCheckPasses|TestAReopenedChangeUsesItsOwnProductionAssessment|TestAnOldProductionReportCannotFinishTheNewAssessment)$' ./internal/workflow
run c-change-count 10m '^(TestEachMultipleOfTheRoundCapTellsTheCountAndGoesOn|TestANextChangeNeverStartsWhileOneIsOpen)$' ./internal/workflow
run c-next-change-steps 10m '^(TestANextChangeRunsTheDefaultStepsAndNotTheLastPlan|TestANextChangeRunsThePlanGivenForIt|TestANextChangeOfARootAsksNoApproval|TestANextChangeOfARootLeavesEachOtherMemberAsItIs|TestTheExperimentsSecondGroupRunsTheDefaultStepsOnItsNextChange)$' ./internal/workflow
run c-tree-fences 10m '^(TestARootsNextChangeKeepsEachMembersFences|TestAWholeTreeRerunRaisesTheTreeGeneration|TestARootsNextChangeLeavesItsArchitectsRunStanding|TestARootsCloseIsFencedOnItsOwnGeneration)$' ./internal/record ./internal/store ./internal/workflow
run c-after-close 10m '^TestAFailAfterACloseOnChecksTellsTheControllerOnce$' ./internal/workflow
run c-wait-visible 10m '^(TestAMergeInMergingDoesNotCloseWhileACheckHasNoPass|TestAMergeWithAnIssueBeneathWaitsInVerifying|TestTheWaitIsOneDocumentReplacedAtEachChange)$' ./internal/workflow
run c-wait-visible 10m '^(TestARootThatWaitsForItsChecksIsNotReleasedAsUnslotted|TestAWaitForChecksIsAWaitByDesign|TestAQuietTreeWhoseRootWaitsForItsChildIsNoStall)$' ./internal/admit
run c-wait-visible 10m '^TestTheStateNamesWhatTheCloseWaitsFor$' ./internal/projection
run c-no-slot 10m '^TestAnIssueInVerifyingHoldsNoAdmissionSlot$' ./internal/admit
run c-standing 10m '^(TestTheDailyTurnNamesEachTermThatStands|TestProductionOnlyWaitIsVisibleAndReconciled)$' ./internal/workflow
run c-running-issues 10m '^(TestTheMigrationAddsVerifyingAndKeepsEveryRow|TestAReleaseLeavesEachClosedIssueClosed|TestTheWayBackOfDoneByChecks|TestTheWayBackRunsForEachProjectInAnyOrder)$' ./internal/store
run c-contract 10m '^TestAnOlderContractSeesMergingAndNoCloseWait$' ./internal/api
echo "=== CHECKS-DONE fails=$fails"
exit $((fails > 0))
