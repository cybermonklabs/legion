#!/usr/bin/env bash
# runs15.sh: run 42, part 14 on main (wip-part14-main), once run 41 is through. Lines in runs15.out
cd /legion/scratch/tmp/impl/login-answer; exec > >(tee runs15.out) 2>&1; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; g() { git -C ../w-lossj "$@"; }
until grep -q 'RUNS14 END' runs14.out; do sleep 5; done; until [ -n "$(g ls-remote origin refs/heads/legion/INFRA-9351.wip-part14-main)" ]; do sleep 5; done
c=$(g rev-parse refs/keep/login-part14-main); echo "part 14 on main $c, base $(g rev-parse refs/keep/p14-main)"
TITLE="INFRA-9351 part 14 on main: two rooms for the decisions" bash run.sh 42 "$c" $E/internal/cipher/natscallout:natscallout_test //:gazelle_test //:changelog_fragments_test //docs/site:broker_reference_test $E:go_vet_linux $(bash apply.sh)
grep 'FAILED\|TIMEOUT\|NO STATUS\|PASSED in\|^ERROR\|--- FAIL\|\.go:[0-9]*:[0-9]*: ' run-42.log | sort -u | cut -c1-260; grep -h 'test command exited\|^LEGION_REMOTE_TEST_EXIT\|refused the Job' run-42.log run-42.console | cut -c1-200 | sort -u; grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-42.console | head -1; echo "RUN42 END"
