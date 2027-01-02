#!/usr/bin/env bash
# carry.sh <new base>: makes a commit of the overlay on the old base, merges it onto the new base, and prints the tree and the conflicts
set -uo pipefail
new=$1; cd "$LEGION_WORKSPACE"; W="$TMPDIR/af60/work"; base=$(cat "$TMPDIR/af60/base")
export GIT_INDEX_FILE="$TMPDIR/af60/index.carry.$$"; trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git read-tree "$base" || exit 1
(cd "$W" && find . -type f -printf '%P\n' | sort) > "$TMPDIR/af60/carry-paths.txt"
sed "s#^#$W/#" "$TMPDIR/af60/carry-paths.txt" | git hash-object -w --no-filters --stdin-paths > "$TMPDIR/af60/carry-blobs.txt" || exit 1
paste -d'\t' "$TMPDIR/af60/carry-blobs.txt" "$TMPDIR/af60/carry-paths.txt" | while IFS=$'\t' read -r blob path; do
  mode=100644; [ -x "$W/$path" ] && mode=100755; printf '%s %s\t%s\n' "$mode" "$blob" "$path"; done | git update-index --add --index-info || exit 1
mine=$(git commit-tree "$(git write-tree)" -p "$base" -m carry)
echo "mine $mine"
git merge-tree --write-tree --name-only "$new" "$mine" > "$TMPDIR/af60/carry-result.txt"; echo "merge exit $?"
cat "$TMPDIR/af60/carry-result.txt" | head -40
