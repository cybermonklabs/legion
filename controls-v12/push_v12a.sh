#!/bin/bash
# push_v12a.sh <worktree>: copy worker v12a's control files to origin as one commit of their own on
# refs/heads/legion/INFRA-7284-v12a-controls, without touching the worktree's branch or index.
worktree=$1
dir=/legion/scratch/tmp/i7284/round/controls-v12
cd "$worktree" || exit 1
index=$(mktemp)
export GIT_INDEX_FILE=$index
git read-tree --empty
for file in "$dir"/v12a.tsv "$dir"/v12a-runs.txt "$dir"/make_v12a.py "$dir"/run_v12a.py "$dir"/push_v12a.sh; do
	[ -f "$file" ] && git update-index --add --cacheinfo "100644,$(git hash-object -w "$file"),controls-v12/$(basename "$file")"
done
while IFS=$'\t' read -r name _; do
	for file in "$dir/$name.patch" "$dir/$name.log"; do
		[ -f "$file" ] && git update-index --add --cacheinfo "100644,$(git hash-object -w "$file"),controls-v12/$(basename "$file")"
	done
done < "$dir/v12a.tsv"
tree=$(git write-tree)
commit=$(git commit-tree "$tree" -m "INFRA-7284 v12a controls")
rm -f "$index"
timeout 300 git push -q origin "$commit:refs/heads/legion/INFRA-7284-v12a-controls" -f
echo "pushed $commit"
