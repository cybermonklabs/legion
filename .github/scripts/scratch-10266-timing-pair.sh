#!/usr/bin/env bash
# Scratch only, never merged: time the harness of the tree --second-ref fetched ($RT_SECOND_ROOT)
# and of this tree in the same pod, alternating, so a slower or busier node weighs on both alike.
# Each round runs scratch-10266-timing.sh once idle and once loaded in each tree.
# usage: scratch-10266-timing-pair.sh [rounds]   (default 3; needs --second-ref)
set -uo pipefail
other=${RT_SECOND_ROOT:?run with --second-ref <commit of the other timing kit>}
rounds=${1:-3}
status=0
for ((r = 1; r <= rounds; r++)); do
  for tree in "$other" "$PWD"; do
    echo "pair: round $r, tree $tree ($(git -C "$tree" log -1 --format=%h HEAD~1 2>/dev/null || echo 'no git'))"
    (cd "$tree" && bash .github/scripts/scratch-10266-timing.sh 1 1 noprofile) || status=1
  done
done
exit "$status"
