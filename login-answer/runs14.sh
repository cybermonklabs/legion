#!/usr/bin/env bash
# runs14.sh: once part 14's two commits are on GitHub: run 40 (the change) and then run 41 (one room for both, has to be red). Lines in runs14.out
cd /legion/scratch/tmp/impl/login-answer; exec > >(tee runs14.out) 2>&1; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; g() { git -C ../w-lossj "$@"; }
c=$(g rev-parse refs/keep/login-part14) r=$(g rev-parse refs/keep/login-part14-red); echo "part 14 $c, red $r"
say() { grep 'FAILED\|TIMEOUT\|NO STATUS\|PASSED in\|^ERROR\|--- FAIL\|\.go:[0-9]*:[0-9]*: \|requests opened in' run-$1.log | sort -u | cut -c1-260; grep -h 'test command exited\|^LEGION_REMOTE_TEST_EXIT\|refused the Job' run-$1.log run-$1.console | cut -c1-200 | sort -u; grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-$1.console | head -1; echo "RUN$1 END"; }
TITLE="INFRA-9351 part 14: two rooms for the decisions" bash run.sh 40 "$c" $E/internal/cipher/natscallout:natscallout_test //:gazelle_test //:changelog_fragments_test $(bash apply.sh); say 40
TITLE="INFRA-9351 part 14: one room for both, has to fail" bash run.sh 41 "$r" '--test-arg=-test.run=^(TestAServiceWaitsForNoSession|TestASessionWaitsForNoService)$' $E/internal/cipher/natscallout:natscallout_test_shard_1; say 41; echo "RUNS14 END"
