#!/usr/bin/env bash
# runs21.sh: part 9, step 1 (run 52), once run 51 has its pod. Lines in runs21.out
cd /legion/scratch/tmp/impl/login-answer; exec > >(tee runs21.out) 2>&1; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
c=$(git -C ../w-lossj rev-parse refs/keep/login-part9-1); echo "part 9, step 1: $c"; rm -f run-52.*
until grep -q 'runs the test' run-51.console 2>/dev/null || grep -q 'ALL END' runs20.out; do sleep 3; done
TITLE="INFRA-9351 part 9, step 1: the settings" bash run.sh 52 "$c" $E/internal/cipher/config:config_test $E/internal/envoylogin:envoylogin_test //docs/site:broker_reference_test //:gazelle_test $E:go_vet_linux
grep 'FAILED\|TIMEOUT\|NO STATUS\|PASSED in\|^ERROR\|--- FAIL\|_test\.go:[0-9]*: \|\.go:[0-9]*:[0-9]*: ' run-52.log | sort -u | cut -c1-300
grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-52.console | head -1; echo "RUN52 END $(date -u +%H:%M:%SZ)"
