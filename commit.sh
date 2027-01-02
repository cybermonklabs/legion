#!/bin/bash
# usage: commit.sh <tree with the files> <parent> <message file> <branch> <path...>; prints the commit it pushed
set -euo pipefail
W=$1 PARENT=$2 MSG=$3 BRANCH=$4; shift 4
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git
GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/st/index.XXXX"); export GIT_INDEX_FILE
git read-tree "$PARENT"
paste <(printf "$W/%s\n" "$@" | git hash-object -w --no-filters --stdin-paths) <(printf '%s\n' "$@") |
  awk -F'\t' '{print "100644 " $1 "\t" $2}' | git update-index --add --index-info
commit=$(git commit-tree "$(git write-tree)" -p "$PARENT" -F "$MSG")
rm -f "$GIT_INDEX_FILE"
git push -q origin "$commit:refs/heads/$BRANCH"
echo "$commit"
