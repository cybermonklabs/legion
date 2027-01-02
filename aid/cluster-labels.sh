#!/bin/bash
# cluster-labels.sh <full commit> <log name> <target of cmd/listener>...
R=$1; N=$2; shift 2; C=$TMPDIR/i7055/cluster; L=(); for t in "$@"; do L+=(--bazel "//packages/envoy/cmd/listener:$t"); done
cd $TMPDIR/i7055/bench; "$LEGION_REMOTE_TEST" --ref $R --out $C/$N.log "${L[@]}" > $C/$N.out 2>&1
echo "== $(grep -oE 'bazel at [0-9a-f]+' $C/$N.out | head -1)"
grep -hE '^//.* (PASSED|FAILED|TIMEOUT)|REMOTE_TEST_EXIT' $C/$N.log | sed -E 's/ +/ /g; s/.*listener://' | sort -u
bash $TMPDIR/i7055/ran.sh $N | tail -n +2 | awk '{p+=$3; f+=$5} END {print "tests passed", p, "failed", f}'; date -u +%T
