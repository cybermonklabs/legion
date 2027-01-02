#!/usr/bin/env bash
# keep.sh: puts the tester's schedules and push scripts on scratch/INFRA-8612-tester-files, a branch that holds nothing else
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612; B=refs/heads/scratch/INFRA-8612-tester-files
cd $T; shopt -s nullglob
all=(gh/tester.yaml cfinal/repair/*.ts *.sh *.ts *.py pack.txt stop7.txt tester-runs.md v34-coverage.md command-restart-finding.md control-pairing-gap.md early-natural-results.md dropped-hook-finding.md d-first-head-results.md sql-silence-gap.md later/host-records-*.ts later/*.py later/*.sh later/*.md later/*.txt later/*.json later/*.commit later/*.patch later/*.new later/*.Dockerfile later/next/* later/e-next/{2.1.*,retry-stop,matrix*,commits}.txt later/e-next/*.{commit,patch,py,sh} later/d-controls/patches/*.patch later/d-controls/*.json later/{d-*,listener-change*,unread-sharp}/*.{ts,py,sh,md,json,patch,commit,push,yaml} later/{d-*,listener-change*}/matrix*.txt l14615/*.sh l14615/cases.ts)
grep -LiE 'the[o]rem|gs:/[/]|g[c]loud|pkg\.de[v]|\.sv[c]|LEGION_REMOTE_TES[T]|Bearer [A-Za-z0-9]{12}|\.ts\.ne[t]|tail[0-9a-f]{6}|AGE-SECRE[T]' "${all[@]}" 2>/dev/null | sort -u > $T/keep.files || true
echo "left out: $(( ${#all[@]} - $(wc -l < $T/keep.files) ))"
export GIT_INDEX_FILE=$T/keep.index; rm -f "$GIT_INDEX_FILE"
paste <(while read -r f; do [ -x "$f" ] && echo 100755 || echo 100644; done < $T/keep.files) <(sed "s#^#$T/#" $T/keep.files | git -C $W hash-object -w --no-filters --stdin-paths) $T/keep.files | awk -F'\t' '{print $1" "$2"\t"$3}' | git -C $W update-index --add --index-info
P=$(git -C $W ls-remote origin $B | cut -f1); [ -z "$P" ] || git -C $W cat-file -e $P 2>/dev/null || git -C $W fetch -q origin $P
C=$(git -C $W commit-tree "$(git -C $W write-tree)" ${P:+-p $P} -m "scratch: the tester's schedules and push scripts (INFRA-8612)"$'\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
unset GIT_INDEX_FILE; git -C $W push origin "$C:$B"; echo "$(wc -l < $T/keep.files) files at $C"; rm -f $T/keep.index $T/keep.files
