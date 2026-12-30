#!/bin/bash
# The compile target on a snapshot whose model has the old name again; the worktree is cut anew before the run begins.
set -uo pipefail
w=/legion/scratch/tmp/wa-model out=$(mktemp -d /legion/scratch/tmp/p5work/oldname.XXXXXX)
exec 9>/legion/scratch/tmp/waya/snap.lock; flock 9
sed -i 's/\bisRepeat\b/repeated/g' $w/tests/models/way-a/way_a.qnt; grep -c '\brepeated\b' $w/tests/models/way-a/way_a.qnt
/legion/scratch/tmp/waya/scripts/snap.sh $w INFRA-8633-rbz-model "$out/commit" > /dev/null; code=$?
/legion/scratch/tmp/waya/p5s5/make.sh $w | sed -n 1,2p
flock -u 9; [ $code = 0 ] || exit 3
/legion/scratch/tmp/waya/scripts/rt.sh "$out/log" --ref "$(cat "$out/commit")" --bazel //tests/models:way_a_tlc_mains_compile --mem 24Gi --work-disk 100Gi
f=$(grep -o '/legion/scratch/tmp/legion-remote-test-[^ ]*\.log' "$out/log" | tail -1); echo "commit $(cat "$out/commit"), log $f"
grep -E '^//.*(PASSED|FAILED|TIMEOUT)|compile-tlc-mains|error:|compile to TLA' "$f" | cut -c1-600
