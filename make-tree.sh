#!/usr/bin/env bash
# make-tree.sh <worktree> <name>: writes the worktree's files of files-now.txt over HEAD as one tree object, keeps it under refs/tmp/<name>-tree, and prints it with its parent.
set -euo pipefail
TMPDIR=/legion/scratch/tmp; W=$1; L=$TMPDIR/comment-list-work/files-now.txt; export GIT_NO_LAZY_FETCH=1
I=$(mktemp -p $TMPDIR ct-idx.XXXXXX); cd "$W"; cp "$(git rev-parse --path-format=absolute --git-path index)" $I
export GIT_INDEX_FILE=$I; git read-tree HEAD; xargs -a $L git add --all --; T=$(git write-tree)
git update-ref "refs/tmp/$2-tree" $T; rm -f $I
echo "tree $T parent $(git rev-parse HEAD) files $(git diff-tree -r --name-only HEAD $T | wc -l) of $(wc -l < $L) listed"
