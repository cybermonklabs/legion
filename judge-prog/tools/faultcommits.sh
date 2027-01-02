#!/usr/bin/env bash
# faultcommits.sh BASE TIP BRANCH: each stored fault of patches5.txt that differs between BASE and TIP, as a commit with TIP's tree and that fault, in one chain on TIP; pushed as BRANCH; the list "NAME SHA PACKAGE TEST" in fault-list.txt
set -uo pipefail; cd /legion/scratch/tmp/impl; L=$PWD/judge-prog/faults; g() { git -C w-lossj "$@"; }; tip=$(g rev-parse "$2^{commit}"); par=$tip; : > $L/fault-list.txt
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
d=$(mktemp -d); GIT_INDEX_FILE=$d/tip g read-tree $tip
while read -r p; do n=$(basename "$p" .patch); t=$d/t; rm -rf "$t"; mkdir "$t"; g show "$tip:$p" > $d/p
  mapfile -t f < <(sed -n 's|^+++ b/||p' $d/p); g archive $tip -- "${f[@]}" | tar -x -C $t; patch -s -p1 --batch --forward -d $t -i $d/p || { echo "NOT APPLIED $n"; continue; }
  cp $d/tip $d/ix; for x in "${f[@]}"; do printf '100644 %s\t%s\n' "$(g hash-object -w --path="$x" $t/$x)" "$x"; done | GIT_INDEX_FILE=$d/ix g update-index --index-info
  tr=$(GIT_INDEX_FILE=$d/ix g write-tree --missing-ok); par=$(printf 'scratch: the stored fault %s\n' "$n" | g commit-tree $tr -p $par)
  pk=$(sed -n 's/^# package: //p' $d/p); sed -n 's/^# must fail: //p' $d/p | while read -r m; do echo "$n $par $pk $m" >> $L/fault-list.txt; done
done < <(g diff --name-only "$1" "$tip" -- packages/envoy | grep '/mutants/.*\.patch$')
g update-ref refs/keep/judge-prog-faults $par; g push -q -f origin "$par:refs/heads/$3" 2>&1 | grep -v ^remote; echo "pushed $par"; cat $L/fault-list.txt; rm -rf "$d"
