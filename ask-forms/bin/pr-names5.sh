#!/usr/bin/env bash
# the migrations that open pull requests add and main never had, and which of them name my things
set -u
T="$TMPDIR/af60"; D=packages/envoy/internal/dispatch/store/migrations; G="$T/prs.git"; U=https://github.com/cybermonklabs/legion
git -C "$LEGION_WORKSPACE" log --no-renames --diff-filter=A --name-only --format= "$(cat "$T/base")" -- "$D" | sed 's#.*/##' | sort -u > "$T/ever.txt"; echo "names ever on main: $(wc -l < "$T/ever.txt")"
{ cut -f1,2 "$T/open-prs.tsv"; cat "$T/big-prs.tsv"; } | sort -u > "$T/pr-heads.tsv"; echo "heads $(wc -l < "$T/pr-heads.tsv")"
: > "$T/failed.txt"; : > "$T/new-of-prs.tsv"; cd "$TMPDIR"
while IFS=$'\t' read -r n sha; do
  ok=; for try in 1 2 3 4 5 6; do
    if legion gh api "repos/cybermonklabs/legion/git/trees/$sha:$D" --jq '"TRUNCATED \(.truncated)", (.tree[].path|select(endswith(".up.sql")))' > "$T/tree.out" 2>"$T/f.err" && grep -q '^TRUNCATED false' "$T/tree.out"; then ok=1; break; fi; sleep 3; done
  [ -n "$ok" ] || { echo "tree #$n $(tail -c 120 "$T/f.err")" >> "$T/failed.txt"; continue; }
  grep -v '^TRUNCATED' "$T/tree.out" | sort | comm -23 - "$T/ever.txt" | sed "s/^/$n\t$sha\t/" >> "$T/new-of-prs.tsv"
done < "$T/pr-heads.tsv"
echo "new files $(wc -l < "$T/new-of-prs.tsv") in $(cut -f1 "$T/new-of-prs.tsv" | sort -u | wc -l) pull requests"
r=0; while IFS=$'\t' read -r n sha b; do
  if curl -fsS --retry 4 --retry-all-errors --max-time 30 "https://raw.githubusercontent.com/cybermonklabs/legion/$sha/$D/$b" -o "$T/one.sql" 2>"$T/one.err"; then r=$((r+1))
    hit=$(grep -oiE 'graph_edges|merge_bot_tree_checks|github_read_claims|ask_followers' "$T/one.sql" | sort | uniq -c | tr '\n' ' '); [ -n "$hit" ] && echo "#$n $b :: $hit"
  else echo "read #$n $b $(head -c 120 "$T/one.err")" >> "$T/failed.txt"; fi
done < "$T/new-of-prs.tsv"
echo "read $r; failed $(wc -l < "$T/failed.txt")"; cat "$T/failed.txt"
echo "versions from 20270102050000:"; awk -F'\t' '$3>="20270102050000"{print "#"$1" "$3}' "$T/new-of-prs.tsv" | sort -k2; echo done
