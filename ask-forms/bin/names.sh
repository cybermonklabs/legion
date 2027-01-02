#!/usr/bin/env bash
# the names of the removed forms on a commit, path by path; a path that could not be read is listed
set -u
T="$TMPDIR/af60"; cd "$LEGION_WORKSPACE"; N=$1; out=$2; : > "$out"; : > "$out.failed"
P='merge_bot_tree_checks|github_read_claims|ask_followers|registry-legacy-process-identity|unsealed-awareness|keyed-notifications|asks-arms'
{ git ls-tree --name-only "$N" | grep -vxE 'packages'; git ls-tree --name-only "$N" packages/ | grep -vxE 'packages/envoy|packages/dispatch'; git ls-tree --name-only "$N" packages/dispatch/ | grep -v 'packages/dispatch/e2e$'; git ls-tree --name-only "$N" packages/dispatch/e2e/ | grep -v __recordings__; git ls-tree --name-only "$N" packages/envoy/ | grep -v 'packages/envoy/internal$'; git ls-tree --name-only "$N" packages/envoy/internal/ | grep -v 'internal/dispatch$'; git ls-tree --name-only "$N" packages/envoy/internal/dispatch/; } > "$out.paths"
while read -r p; do ok=; for try in 1 2 3 4; do
    git --no-pager -c pack.threads=1 grep --threads=1 -nIE "$P" "$N" -- "$p" > "$out.one" 2>"$out.err"; rc=$?
    if [ $rc -le 1 ]; then ok=1; cat "$out.one" >> "$out"; break; fi; sleep 3; done
  [ -n "$ok" ] || echo "$p rc=$rc $(tail -c 100 "$out.err")" >> "$out.failed"
done < "$out.paths"
echo "paths $(wc -l < "$out.paths") failed $(wc -l < "$out.failed") hits $(wc -l < "$out")"; cat "$out.failed"
(cd "$T/work"; find . -type f | sed 's|^\./||' | sort) > "$T/mine.txt"
echo "files outside my change and outside migrations:"; cut -d: -f2 "$out" | sort | uniq -c | awk '{print $2" "$1}' | grep -v '/store/migrations/' | grep -vFf <(sed 's/$/ /' "$T/mine.txt")
