#!/usr/bin/env bash
# runs20.sh: part 14's second commit. Run 49: all labels; run 50: four faults at once, each new test red, and the time of an opening, without the race detector; run 51: the three stored faults by airlock-mutants.sh. A run is launched once the one before it has its pod. Lines in runs20.out
cd /legion/scratch/tmp/impl/login-answer; exec > >(tee runs20.out) 2>&1; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; g() { git -C ../w-lossj "$@"; }
c=$(g rev-parse refs/keep/login-part14-2) r=$(g rev-parse refs/keep/login-part14-2-red); echo "second commit $c, red $r"
until [ "$(g ls-remote origin refs/heads/legion/INFRA-9351.wip-part14-2-red | cut -f1)" = "$r" ]; do sleep 3; done
rm -f run-49.* run-50.* run-51.*
id() { grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-$1.console | head -1; echo "RUN$1 END $(date -u +%H:%M:%SZ)"; }
placed() { until grep -q 'runs the test' run-$1.console 2>/dev/null || ! kill -0 $2 2>/dev/null; do sleep 2; done; }
{ TITLE="INFRA-9351 part 14: all labels at the second commit" bash run.sh 49 "$c" $E/internal/cipher/natscallout:natscallout_test //:gazelle_test //:changelog_fragments_test //docs/site:broker_reference_test $E:go_vet_linux $(bash apply.sh)
grep 'FAILED\|TIMEOUT\|NO STATUS\|PASSED in\|^ERROR\|--- FAIL\|\.go:[0-9]*:[0-9]*: ' run-49.log | sort -u | cut -c1-260; id 49; } &
placed 49 $!
{ TITLE="INFRA-9351 part 14: four faults at once, has to fail" bash run.sh 50 "$r" '--test-arg=-test.run=^(TestAFullRoomRefusesItsOwnAlone|TestAServiceComesInBehindAFloodOfTheSubscription|TestTheOpeningIsBoundedAndHoldsUpNoDelivery|TestTheWaitForTheOpeningCountsAgainstTheBudget|TestTheCheckedRequestDecidesWhateverItsRoom|TestTheOpeningOfABurstIsMeasured)$' $E/internal/cipher/natscallout:natscallout_times_test
grep -h 'MEASURED\|--- FAIL\|Messages: \|Error:  \|\.go:[0-9]*:[0-9]*: \|FAILED\|^ERROR' run-50.log | sort -u | cut -c1-260; id 50; } &
placed 50 $!
LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref "$c" --cpus 8 --mem 32Gi --title "INFRA-9351: part 14's stored faults" --out "$PWD/run-51.log" \
  --script packages/envoy/scripts/airlock-mutants.sh nats-login-receipt-by-another-clock nats-session-path-request-without-a-time-as-1970 nats-login-one-room-for-both >run-51.console 2>&1; echo "run 51 exit $?"
grep -hE '^(PASS|FAIL|UNKNOWN|BASELINE)|mutants, |TEST_EXIT' run-51.log | cut -c1-300 | sort -u; id 51; wait; echo "ALL END"
