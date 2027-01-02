#!/usr/bin/env bash
# runs22.sh: part 14's red commit at the new head (run 53). Lines in runs22.out
cd /legion/scratch/tmp/impl/login-answer; exec > runs22.out 2>&1; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
r=$(git -C ../w-lossj rev-parse refs/keep/login-part14-2-red); echo "red $r"; rm -f run-53.*
TITLE="INFRA-9351 part 14: four faults at once, has to fail" bash run.sh 53 "$r" '--test-arg=-test.run=^(TestAFullRoomRefusesItsOwnAlone|TestAServiceComesInBehindAFloodOfTheSubscription|TestTheOpeningIsBoundedAndHoldsUpNoDelivery|TestTheWaitForTheOpeningCountsAgainstTheBudget|TestTheCheckedRequestDecidesWhateverItsRoom|TestTheOpeningOfABurstIsMeasured)$' $E/internal/cipher/natscallout:natscallout_times_test
grep -h 'MEASURED\|--- FAIL\|Messages: \|Error:  \|\.go:[0-9]*:[0-9]*: \|FAILED\|^ERROR\|gave up waiting\|deadline exceeded' run-53.log | sort -u | cut -c1-260
grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-53.console | head -1; echo "RUN53 END $(date -u +%H:%M:%SZ)"
