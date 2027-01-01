#!/usr/bin/env bash
# Checks out a pull request's merge commit in .worktrees/source from the objects of the root checkout.
#
# The ci job checks the comparison base out at the workspace root, one commit deep with every blob.
# The step that runs this script has fetched the merge into the root one commit deep too, with the
# root's commit as the fetch's have, so GitHub sent only what the merge changes, not the whole tree a
# second time. This script reserves .worktrees, gives .worktrees/source a repository of its own that
# holds the root's objects, and checks the merge out there: the state a depth-1 actions/checkout of
# the merge leaves. It runs in the workspace root and needs GITHUB_SHA and GITHUB_REF
# (refs/pull/<number>/merge).
set -euo pipefail

# The reservation fails if the root's commit tracks .worktrees or links it elsewhere.
mkdir -- .worktrees
source=.worktrees/source
git -c init.defaultBranch=main init --quiet -- "$source"
git -C "$source" remote add origin "$(git remote get-url origin)"
git -C "$source" config --local gc.auto 0
# Hard links: Git changes no object file in place, and neither repository runs gc.
cp -al -- "$(git rev-parse --git-path objects)/." "$source/.git/objects/"
# The merge and the root's commit are shallow: their parents are not here.
cp -- "$(git rev-parse --git-path shallow)" "$source/.git/shallow"
# A partial root lacks blobs of its commit, and so the fetch sent none of them. With the root's
# promisor settings, the checkout fetches those blobs.
for key in remote.origin.promisor remote.origin.partialclonefilter; do
  if value=$(git config --get "$key"); then git -C "$source" config --local "$key" "$value"; fi
done
git -C "$source" update-ref "refs/remotes/${GITHUB_REF#refs/}" "$GITHUB_SHA"
git -C "$source" checkout --quiet --force --detach "$GITHUB_SHA"
