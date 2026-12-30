#!/bin/bash
# probe.sh <worktree> <log> [<plan>]: snapshot the worktree and run, in one build-service call, every test file and planned fault,
# each core start with every core property, and a short trace for the Go package.
set -uo pipefail
p5=/legion/scratch/tmp/waya/p5 s5=/legion/scratch/tmp/waya/p5s5 out=$(mktemp -d /legion/scratch/tmp/p5work/probe.XXXXXX)
b() { gzip -9 -c "$1" | base64 -w0; }
exec 9>/legion/scratch/tmp/waya/snap.lock; flock 9
/legion/scratch/tmp/waya/scripts/snap.sh "$1" INFRA-8633-rbz-model "$out/commit" > /dev/null || { echo "no snapshot"; exit 3; }
flock -u 9
cmd="mkdir -p /tmp/p /tmp/x"
for x in split:$p5/probe-split.sh core:$s5/probe-core.sh trace:$p5/probe-traces.sh plan:${3:-$s5/plan.txt}; do cmd="$cmd; echo $(b "${x#*:}") | base64 -d | gunzip > /tmp/p/${x%%:*}"; done
cmd="$cmd; bash /tmp/p/split /tmp/p/plan 14; bash /tmp/p/core 14; bash /tmp/p/trace"
echo "commit $(cat "$out/commit"), command of ${#cmd} bytes"
/legion/scratch/tmp/waya/scripts/rt.sh "$2" --ref "$(cat "$out/commit")" --cpus 14 --mem 40Gi --sh "$cmd"; echo "PROBE_EXIT=$?"
f=$(grep -o '/legion/scratch/tmp/legion-remote-test-[^ ]*\.log' "$2" | tail -1); cp "$f" "$2.full"
echo "typecheck: $(grep -c '^== typecheck.*exit 0' "$2.full") ok"; grep '^== typecheck' "$2.full" | grep -v 'exit 0'
echo "== scripts on the form"; grep -A12 '^== none' "$2.full" | grep -v '^ITF\|^TRACE' | cut -c1-230
echo "== core starts that break"; grep '^== core' "$2.full" | grep -v 'exit 0'; echo "core runs ok: $(grep -c '^== core.*exit 0' "$2.full")"
grep '^seed \|^TRACE' "$2.full"
