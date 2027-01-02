#!/usr/bin/env bash
# runs24.sh: part 9, step 2. Run 55: the labels; run 56: eight faults at once, has to fail. Each is launched once the one before it has its pod. Lines in runs24.out
cd /legion/scratch/tmp/impl/login-answer; exec > runs24.out 2>&1; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
c=$(git -C ../w-lossj rev-parse refs/keep/login-part9-2) r=$(git -C ../w-lossj rev-parse refs/keep/login-part9-2-red); echo "part 9, step 2: $c, red $r"; rm -f run-55.* run-56.*
placed() { until grep -q 'runs the test' run-$1.console 2>/dev/null || ! kill -0 $2 2>/dev/null; do sleep 2; done; }
said() { grep 'FAILED\|TIMEOUT\|NO STATUS\|PASSED in\|^ERROR\|--- FAIL\|Messages: \|Error:  \|\.go:[0-9]*:[0-9]*: ' run-$1.log | sort -u | cut -c1-300; grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-$1.console | head -1; echo "RUN$1 END $(date -u +%H:%M:%SZ)"; }
until grep -q 'runs the test' run-54.console 2>/dev/null || grep -q 'RUN54 END' runs23.out; do sleep 3; done
L="$E/internal/cipher/loginwire:loginwire_test $E/internal/cipher/loginclient:loginclient_test $E/internal/envoylogin:envoylogin_test"
{ TITLE="INFRA-9351 part 9, step 2: the questions for a path" bash run.sh 55 "$c" $L $E/internal/cipher/config:config_test //docs/site:broker_reference_test //:gazelle_test $E:go_vet_linux; said 55; } &
placed 55 $!
{ TITLE="INFRA-9351 part 9, step 2: eight faults at once, has to fail" bash run.sh 56 "$r" $L; said 56; } &
wait %1 %2; echo "ALL END"
