#!/usr/bin/env bash
# usage: push-tools.sh <pushed commit of edits-rules-wip> <old head of edits-rules-tools> : the scripts beside that commit
set -eu
cd /legion/scratch/tmp/er-wt; T=/legion/scratch/tmp/er-tools; p=$1; old=$2
export GIT_INDEX_FILE=$(mktemp -u /legion/scratch/tmp/er-index-XXXX); git read-tree "$p"
for f in README-tools.md RUNS.md brief.md loop-notes.md departures.md messages.txt commit-push.sh docs12.sh fetch.sh follow.sh job.sh push.sh push-tools.sh pushtry.sh record.sh row.sh seen.sh serve4.sh try.sh gen.ts patch-gen.ts opens.py rows_diff.py show.py take.py bazel.sh probe.sh probe1.ts probe2.ts reply-draft.md split.py only-go.txt only-go.mjs only-go.sh goloop/v8.sh goloop/controls.sh; do
  m=100644; [ -x "$T/$f" ] && m=100755; printf '%s %s\ter-tools/%s\n' $m "$(git hash-object -w "$T/$f")" "$(basename "$f")"
done | git update-index --add --index-info
t=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
c=$(printf 'scratch: the tools of edits-rules, not for main\n\nOmp-Session: 01a2d58a-7b71-7e36-b3dc-69edff5327cc\nLegion-Role: implementer\n' | git commit-tree "$t" -p "$old" -p "$p")
"$T/push.sh" "$c" infra-8402/edits-rules-tools "$old" "$old" "$p" >&2
echo "$c"
