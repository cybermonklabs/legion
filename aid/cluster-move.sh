#!/bin/bash
# cluster-move.sh <full commit> <log name> [label suffix...]
R=$1; N=$2; shift 2; C=$TMPDIR/i7055/cluster; S=//packages/envoy/internal/roleservice/server
L=(); for t in "${@:-server_group_move_steps_test server_group_move_killed_before_the_last_copy_test server_group_move_killed_from_the_last_copy_on_test server_group_move_back_killed_before_the_last_copy_test server_group_move_back_killed_from_the_last_copy_on_test}"; do for u in $t; do L+=(--bazel "$S:$u"); done; done
cd $TMPDIR/i7055/bench; "$LEGION_REMOTE_TEST" --ref $R --out $C/$N.log "${L[@]}" > $C/$N.out 2>&1
echo "== $(grep -oE 'bazel at [0-9a-f]+' $C/$N.out | head -1)"
grep -hE '^//.* (PASSED|FAILED|TIMEOUT)|REMOTE_TEST_EXIT' $C/$N.log | sed -E 's/ +/ /g' | sort -u
grep -hE 'Messages:|Should be|movers died|died|the stop on|lasted too long|gave up|"try again"' $C/$N.log | sed -E 's/^\s+//; s/^[a-z_]+_test.go:[0-9]+: //' | cut -c1-240 | sort | uniq -c | sort -rn | head -45
date -u +%T
grep -haE 'AID|dies at' $C/$N.log | sed -E 's/^\s+[a-z_]+_test.go:[0-9]+: //' | cut -c1-330 > $C/$N.aid; wc -l < $C/$N.aid
