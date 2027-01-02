#!/usr/bin/env bash
# save.sh <message-file> <remote branch> [parent]
set -euo pipefail
W="$TMPDIR/af60/work"; cd "$LEGION_WORKSPACE"
parent=${3:-$(cat "$TMPDIR/af60/base")}
export GIT_INDEX_FILE="$TMPDIR/af60/index.$$"
trap 'rm -f "$GIT_INDEX_FILE" "$TMPDIR/af60/list.$$"' EXIT
git read-tree "$parent"
list="$TMPDIR/af60/list.$$"; (cd "$W" && find . -type f -printf '%m %P\n' | sort -k2) > "$list"
paste -d' ' <(cut -d' ' -f1 "$list" | sed -E 's/^.*[1357]..$/100755/; t; s/^.*$/100644/') <(cut -d' ' -f2- "$list" | sed "s#^#$W/#" | git hash-object -w --no-filters --stdin-paths) <(cut -d' ' -f2- "$list") \
  | sed -E 's/^([0-9]+) ([0-9a-f]+) /\1 \2\t/' | git update-index --add --index-info
if [ -s "$TMPDIR/af60/deleted.txt" ]; then git update-index --force-remove --stdin < "$TMPDIR/af60/deleted.txt"; fi
tree=$(git write-tree)
commit=$(git commit-tree "$tree" -p "$parent" -F "$1")
echo "$commit" > "$TMPDIR/af60/last-commit"
git diff --stat "$parent" "$commit" | tail -40
echo "commit $commit"
case "$2" in scratch/INFRA-10507-implementer-2*) git -c pack.threads=1 -c pack.windowMemory=16m -c pack.window=2 push --force origin "$commit:refs/heads/$2" ;; *) git push origin "$commit:refs/heads/$2" ;; esac
