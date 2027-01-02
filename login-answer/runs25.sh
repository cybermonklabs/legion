#!/usr/bin/env bash
# runs25.sh: part 9, step 2 again. Run 57: the labels, with the guides' line breaks; run 58: a client that outwaits its caller, has to fail. Lines in runs25.out
cd /legion/scratch/tmp/impl/login-answer; exec > runs25.out 2>&1; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
c=$(git -C ../w-lossj rev-parse refs/keep/login-part9-2) r=$(git -C ../w-lossj rev-parse refs/keep/login-part9-2-red); echo "part 9, step 2: $c, red $r"; rm -f run-57.* run-58.*
placed() { until grep -q 'runs the test' run-$1.console 2>/dev/null || ! kill -0 $2 2>/dev/null; do sleep 2; done; }
said() { grep 'FAILED\|TIMEOUT\|NO STATUS\|PASSED in\|^ERROR\|--- FAIL\|Messages: \|Error:  \|_path_test\.go:[0-9]*: \|\.go:[0-9]*:[0-9]*: ' run-$1.log | sort -u | cut -c1-300; grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-$1.console | head -1; echo "RUN$1 END $(date -u +%H:%M:%SZ)"; }
C=$E/internal/cipher
{ TITLE="INFRA-9351 part 9, steps 1 and 2" bash run.sh 57 "$c" $C/loginwire:loginwire_test $C/loginclient:loginclient_test $C/oauth:oauth_test $C/config:config_test $E/internal/envoylogin:envoylogin_test //scripts:bun_test_semantic_line_breaks_guides //docs/site:broker_reference_test //:gazelle_test $E:go_vet_linux; said 57; } &
placed 57 $!
{ TITLE="INFRA-9351 part 9, step 2: a client that outwaits its caller, has to fail" bash run.sh 58 "$r" '--test-arg=-test.run=^TestATokenIsGivenWhileTheProgramIsSilent$' $C/oauth:oauth_test; said 58; } &
wait %1 %2; echo "ALL END"
