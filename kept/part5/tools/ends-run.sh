#!/bin/bash
# ends-run.sh <log> [<git tree>]: snapshot the tree (the worktree by default) and run ends.sh with ends.txt on it.
set -uo pipefail
w=${2:-/legion/scratch/tmp/wa-model} d=/legion/scratch/tmp/p5work out=$(mktemp -d /legion/scratch/tmp/p5work/ends.XXXXXX)
exec 9>/legion/scratch/tmp/waya/snap.lock; flock 9
/legion/scratch/tmp/waya/scripts/snap.sh $w INFRA-8633-rbz-model "$out/commit" > /dev/null || exit 3
flock -u 9
b() { gzip -9 -c "$1" | base64 -w0; }
cmd="mkdir -p /tmp/p; echo $(b $d/ends.sh) | base64 -d | gunzip > /tmp/p/ends.sh; echo $(b $d/ends.txt) | base64 -d | gunzip > /tmp/p/seeds; bash /tmp/p/ends.sh"
/legion/scratch/tmp/waya/scripts/rt.sh "$1" --ref "$(cat "$out/commit")" --cpus 14 --mem 40Gi --sh "$cmd"; echo "exit $?"
f=$(grep -o '/legion/scratch/tmp/legion-remote-test-[^ ]*\.log' "$1" | tail -1); cp "$f" "$1.full"; grep -c '^END' "$1.full"
