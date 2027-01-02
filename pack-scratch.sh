#!/usr/bin/env bash
# pack-scratch.sh <worktree>: writes the scripts and the second part of the list as one tree object under refs/tmp/comment-list-scratch-tree. It is no part of a pull request.
set -euo pipefail
TMPDIR=/legion/scratch/tmp; W=$TMPDIR/comment-list-work; export GIT_NO_LAZY_FETCH=1; cd "$1"
I=$(mktemp -p $TMPDIR sc-idx.XXXXXX); rm -f $I; export GIT_INDEX_FILE=$I
add() { git update-index --add --cacheinfo "100644,$(git hash-object -w "$1"),$2"; }
for f in remote-check-fast.sh join.sh make-tree.sh pack-scratch.sh today-full.sh today-full-body.sh files-now.txt; do add $W/$f $f; done
add $TMPDIR/remote/sh.sh sh.sh; add $TMPDIR/remote/dh-reds.part dh-reds.part; add $TMPDIR/briefs/comments-list-contract.md contract.md
for f in apply.py resolve.py messages_test_part.go; do add $W/after-11493/$f after-11493/$f; done
add $TMPDIR/form-11493/ReadPosts/to-11493.py after-11493/to-11493.py
for f in $W/part2/*.py $W/part2/*.go; do add $f part2/$(basename $f); done
T=$(git write-tree); git update-ref refs/tmp/comment-list-scratch-tree $T; rm -f $I; echo "scratch tree $T"; git ls-tree -r --name-only $T | tr '\n' ' '
