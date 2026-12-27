#!/usr/bin/env bash
set -u
root=$(git rev-parse --show-toplevel) || exit 70
cd "$root" || exit 70
ctl=$root/fill-controls
logs=/work/tmp/fillctl-logs
mkdir -p "$logs" || exit 70

tests=(
  TestATaskRunStartsFillKilledInABatchRedoesOnlyThatBatch
  TestTheTaskRunStartsFillRefillsAVersionWrittenBehindItsPosition
  TestTheTaskRunStartsFillFillsAVersionWrittenAfterItsEnd
  TestAnUnreadableVersionIsReadOnceReportedOnceAndNotOwed
  TestATaskRunStartsBatchCommitsBeforeItsPassEndsAndSizesItsReadsToThePass
  TestTaskRunStartsOwedCountsAVersionWithTextAndNoValue
  TestATaskRunStartsRefillReadsAnOwedDocumentFromItsFirstVersion
  TestATaskRunStartsRefillFindsAPlanDocumentTheSearchNeverSaw
  TestATaskRunStartsRefillSearchesALongDocumentWithNoPlanTaskInBoundedResumableBatches
  TestTheTaskRunStartsWalkLeavesADocumentTheSearchDidNotReadToTheRefill
  TestATaskRunStartsRefillResumesFromItsStoredPositionInTheDocumentItIsFilling
  TestAStartThatFindsNothingOwedClearsAPositionLeftAtADocumentsLastVersion
  TestATaskRunStartsBatchReadsEveryPageBeforeItWritesAndCarriesEachRunAcrossThem
  TestAnUnreadableVersionsRecordAndReportHoldNoDocumentText
  TestCorruptDeltaWrapsErrCorruptVersion/task_run_refill_isolates_unreadable_text
  TestAPlanWriteReadsEarlierVersionsWithNoValueAtMost128AtATime
  TestAStepOnServerIsReadyAndMigrateEndsWhileTheTaskRunStartsFillIsOwed
  TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled/fill-task-run-starts
  TestUnfinishedBootRepairRetriesWithCappedExponentialBackoff
  TestMigrateNamesASettingItDoesNotKnowAtWarnAndGoesOn
  TestMigrateEndsOnARemovedOrInvalidSettingBeforeItOpensTheDatabase
)

controls=(
  "a TestAStepOnServerIsReadyAndMigrateEndsWhileTheTaskRunStartsFillIsOwed"
  "b1 TestATaskRunStartsFillKilledInABatchRedoesOnlyThatBatch"
  "b2 TestATaskRunStartsFillKilledInABatchRedoesOnlyThatBatch"
  "c TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled/fill-task-run-starts"
  "d TestTheTaskRunStartsFillFillsAVersionWrittenAfterItsEnd TestAnUnreadableVersionIsReadOnceReportedOnceAndNotOwed"
  "e TestAnUnreadableVersionIsReadOnceReportedOnceAndNotOwed"
  "f1 TestTaskRunStartsOwedCountsAVersionWithTextAndNoValue TestAnUnreadableVersionIsReadOnceReportedOnceAndNotOwed"
  "f2 TestTheTaskRunStartsFillRefillsAVersionWrittenBehindItsPosition TestTheTaskRunStartsFillFillsAVersionWrittenAfterItsEnd"
  "f3 TestTaskRunStartsOwedCountsAVersionWithTextAndNoValue"
  "g TestATaskRunStartsBatchCommitsBeforeItsPassEndsAndSizesItsReadsToThePass"
  "i1 TestMigrateNamesASettingItDoesNotKnowAtWarnAndGoesOn"
  "i2 TestMigrateEndsOnARemovedOrInvalidSettingBeforeItOpensTheDatabase"
  "w2 TestATaskRunStartsRefillFindsAPlanDocumentTheSearchNeverSaw"
  "w5 TestATaskRunStartsBatchCommitsBeforeItsPassEndsAndSizesItsReadsToThePass"
  "w6 TestATaskRunStartsBatchReadsEveryPageBeforeItWritesAndCarriesEachRunAcrossThem"
  "w7 TestATaskRunStartsBatchReadsEveryPageBeforeItWritesAndCarriesEachRunAcrossThem"
  "w9 TestCorruptDeltaWrapsErrCorruptVersion/task_run_refill_isolates_unreadable_text"
  "w10 TestUnfinishedBootRepairRetriesWithCappedExponentialBackoff"
  "nB TestATaskRunStartsRefillReadsAnOwedDocumentFromItsFirstVersion"
  "nA1 TestATaskRunStartsRefillSearchesALongDocumentWithNoPlanTaskInBoundedResumableBatches"
  "nA2 TestATaskRunStartsRefillSearchesALongDocumentWithNoPlanTaskInBoundedResumableBatches"
  "nC TestAPlanWriteReadsEarlierVersionsWithNoValueAtMost128AtATime"
  "nI1 TestTheTaskRunStartsWalkLeavesADocumentTheSearchDidNotReadToTheRefill"
  "nI3 TestAStartThatFindsNothingOwedClearsAPositionLeftAtADocumentsLastVersion"
  "nI5 TestATaskRunStartsBatchCommitsBeforeItsPassEndsAndSizesItsReadsToThePass"
  "nR1 TestATaskRunStartsRefillResumesFromItsStoredPositionInTheDocumentItIsFilling"
  "nR2 TestATaskRunStartsRefillResumesFromItsStoredPositionInTheDocumentItIsFilling"
  "nD TestAnUnreadableVersionsRecordAndReportHoldNoDocumentText"
)

declare -A baseline
result=""
first=""
unexpected=0

run_test() {
  local label=$1 test=$2
  local log=$logs/$label.log
  local pkg timeout tags="" lazy="" run
  case $test in
    TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled/*)
      pkg=./cmd/dispatch timeout=10m tags=multiprocess lazy=1 ;;
    TestAStepOn* | TestUnfinishedBootRepair* | TestMigrate*)
      pkg=./cmd/dispatch timeout=10m ;;
    TestCorruptDelta* | TestAPlanWrite*)
      pkg=./internal/dispatch/versions timeout=3m ;;
    *)
      pkg=./internal/dispatch/store timeout=3m ;;
  esac
  if [[ $test == */* ]]; then
    run="^${test%%/*}\$/^${test#*/}\$"
  else
    run="^$test\$"
  fi
  local start=$SECONDS
  (
    cd packages/envoy || exit 70
    if [ -n "$lazy" ]; then export DISPATCH_TEST_LAZY_TEMPLATES=1; fi
    go test ${tags:+-tags "$tags"} "$pkg" -run "$run" -count=1 -v -timeout "$timeout"
  ) >"$log" 2>&1
  local code=$?
  local verdict
  verdict=$(grep -E -m1 -- "^[[:space:]]*--- (PASS|FAIL|SKIP): ${test} \(" "$log" | awk '{print $2}' | tr -d :)
  if [ -z "$verdict" ]; then
    if grep -q -- '^panic: test timed out' "$log"; then
      verdict=TIMEOUT
    elif grep -q -E -- '\[(build|setup) failed\]' "$log"; then
      verdict=BUILD-FAILED
    elif grep -q -- 'no tests to run' "$log"; then
      verdict=NO-TESTS
    else
      verdict=UNKNOWN
    fi
  fi
  first=$(grep -E -- '^panic: test timed out|\.go:[0-9]+:[0-9]+: |_test\.go:[0-9]+: ' "$log" | grep -v -- ' storetest: ' | head -1)
  result=$verdict
  echo "FILLCTL $label test=$test exit=$code result=$verdict seconds=$((SECONDS - start))"
  echo "FILLCTL $label first: ${first:-none}"
  grep -E -- '^[[:space:]]*--- (PASS|FAIL|SKIP): |^(PASS|FAIL|ok )|^panic: |\.go:[0-9]+:[0-9]+: |\[(build|setup) failed\]|no tests to run' "$log" | head -40 | sed "s/^/$label| /"
  grep -E -- '_test\.go:[0-9]+: ' "$log" | grep -v -- ' storetest: ' | head -30 | sed "s/^/$label-detail| /"
  grep -A4 -- '^panic: test timed out' "$log" | sed "s/^/$label-timeout| /"
}

clean_tree() {
  git checkout -- packages/envoy || exit 70
  if ! git diff --quiet HEAD -- packages/envoy; then
    echo "FILLCTL tree not clean after restore"
    git status --short
    exit 70
  fi
}

echo "FILLCTL ref $(git rev-parse HEAD) parent $(git rev-parse HEAD^) tree $(git rev-parse 'HEAD^{tree}')"
echo "FILLCTL db ${DISPATCH_TEST_DATABASE_URL:+set} $(go version)"
clean_tree

for test in "${tests[@]}"; do
  label=base__${test//\//_}
  run_test "$label" "$test"
  baseline[$test]=$result
  if [ "$result" != PASS ]; then
    unexpected=1
  fi
done

rows=()
for entry in "${controls[@]}"; do
  read -r id names <<<"$entry"
  clean_tree
  if ! git apply "$ctl/patches/$id.patch"; then
    echo "FILLCTL $id patch did not apply"
    rows+=("$id - APPLY-FAILED")
    unexpected=1
    continue
  fi
  echo "FILLCTL $id applied: $(git diff --stat HEAD -- packages/envoy | tail -1)"
  git diff HEAD -- packages/envoy | sed "s/^/$id-diff| /"
  for test in $names; do
    label=${id}__${test//\//_}
    run_test "$label" "$test"
    rows+=("$id $test baseline=${baseline[$test]} control=$result first=$first")
    case $result in
      PASS | SKIP | NO-TESTS | BUILD-FAILED | UNKNOWN) unexpected=1 ;;
    esac
  done
done
clean_tree

echo "FILLCTL summary"
for test in "${tests[@]}"; do
  echo "FILLCTL-BASE $test ${baseline[$test]}"
done
for row in "${rows[@]}"; do
  echo "FILLCTL-ROW $row"
done
echo "FILLCTL done unexpected=$unexpected"
exit "$unexpected"
