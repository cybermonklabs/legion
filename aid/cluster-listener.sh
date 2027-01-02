#!/bin/bash
# cluster-listener.sh <full commit> <log name> <worktree> <test file or ^regexp$>...: runs the tests of those files of cmd/listener
R=$1; N=$2; W=$3; shift 3; C=$TMPDIR/i7055/cluster; D=$W/packages/envoy/cmd/listener
case $1 in ^*) E=$1 ;; *) E="^($(cd $D && grep -hoE '^func (Test[A-Za-z0-9_]+)' "$@" | sed 's/func //' | paste -sd'|'))\$" ;; esac
cd $TMPDIR/i7055/bench; "$LEGION_REMOTE_TEST" --ref $R --out $C/$N.log --bazel //packages/envoy/cmd/listener:listener_ci_wait_test --test-arg "-test.run=$E" --test-arg -test.v > $C/$N.out 2>&1
echo "== $(grep -oE 'bazel at [0-9a-f]+' $C/$N.out | head -1)"
grep -hE '^//.* (PASSED|FAILED|TIMEOUT)|REMOTE_TEST_EXIT' $C/$N.log | sed -E 's/ +/ /g' | sort -u
echo "passed: $(grep -cE '^--- PASS' $C/$N.log)  failed:"; grep -hE '^ *--- FAIL|Error:  |Messages:|expected:|actual  :|\.go:[0-9]+:[0-9]+: ' $C/$N.log | cut -c1-260 | sort | uniq -c | head -40
date -u +%T
