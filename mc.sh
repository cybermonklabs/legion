#!/bin/bash
# usage: mc.sh <tree with the resolved files> <ours> <theirs> <message file> <branch> <path...>; merges theirs into ours, lays the paths over, pushes
set -euo pipefail
W=$1 OURS=$2 THEIRS=$3 MSG=$4 BRANCH=$5; shift 5
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git
GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/st/index.XXXX"); export GIT_INDEX_FILE
merged=$(git merge-tree --write-tree --name-only --no-messages "$OURS" "$THEIRS") || true
git read-tree "$(head -1 <<<"$merged")"
while read -r path; do
  [ -z "$path" ] && continue
  printf '%s\n' "$@" | grep -qxF "$path" || { echo "unresolved: $path" >&2; exit 1; }
done < <(sed 1d <<<"$merged")
for path in "$@"; do
  if [ -e "$W/$path" ]; then
    mode=$(git ls-files -s "$path" | cut -c1-6); 
    git update-index --add --cacheinfo "${mode:-100644},$(git hash-object -w --no-filters "$W/$path"),$path"
  else git update-index --force-remove "$path"; fi
done
commit=$(git commit-tree "$(git write-tree)" -p "$OURS" -p "$THEIRS" -F "$MSG")
rm -f "$GIT_INDEX_FILE"
git push -q origin "$commit:refs/heads/$BRANCH"
echo "$commit"
