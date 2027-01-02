#!/usr/bin/env bash
# join.sh <worktree> <new base>: moves the uncommitted difference of the worktree to another commit, with a copy of each file kept beside it.
set -u
W=$1; N=$2; K=/legion/scratch/tmp/comment-list-work/kept-$(date -u +%H%M%S); mkdir -p $K; cd $W || exit 1
git diff --binary --no-renames HEAD > $K/tracked.patch; git ls-files -o --exclude-standard packages > $K/untracked.txt
{ git diff --name-only HEAD; cat $K/untracked.txt; } | xargs -I{} cp --parents {} $K/
echo "kept in $K: $(grep -c '^diff --git' $K/tracked.patch) changed, $(wc -l < $K/untracked.txt) new"
git checkout -q -f --detach $N || exit 1
git log -1 --format='now on %H'
git apply --3way $K/tracked.patch; echo "apply exit $?"; git reset -q; git diff --name-only --diff-filter=U
grep -lE '^(<<<<<<<|>>>>>>>)' $(git diff --name-only) 
git diff --stat | tail -40; date -u +%T
