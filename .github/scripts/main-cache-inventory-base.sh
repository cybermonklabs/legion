#!/usr/bin/env bash
# Prints the commit that Main cache compares its test inventory with, and the reason on stderr: the newest
# first-parent commit whose latest run attempt passed the inventory step, whatever else failed in the run.
#
# On a push the step passes only when it has judged everything since its own base, so a failed, cut or dropped
# run leaves its commits to the next run. History gives the order, so a run that ends late changes nothing.
# Only a commit that holds this script counts: an older workflow could compare with the commit before its push.
#
# Usage: main-cache-inventory-base.sh BEFORE [PASSED]
# BEFORE is the commit before the push. PASSED is the newest commit whose whole run passed, if one was found.
set -euo pipefail

before=$1 passed=${2:-}
# Job 164231793123 judged the inventory up to here from d421c85aaeab, where job 163043663584 ended. An unread run,
# a run GitHub no longer keeps and a step with a new name end here, or at a newer pass.
proved=4983f3b8afa02f827d8f8e5d740484727ecad1d3
runs=repos/$GITHUB_REPOSITORY/actions

found() {
  printf '%s\n' "$1"
  printf 'The inventory is compared with %s: %s.\n' "$1" "$2" >&2
  exit 0
}

counts() { [[ -n $(git ls-tree --full-tree --name-only "$1" -- .github/scripts/main-cache-inventory-base.sh) ]]; }

history=$(git rev-list --first-parent "$before")
declare -A failed=()
if answer=$(gh api "$runs/workflows/main-cache.yaml/runs?branch=main&event=push&status=failure&per_page=100" \
     --jq '.workflow_runs[] | select(.conclusion == "failure") | "\(.head_sha) \(.id)/attempts/\(.run_attempt)"'); then
  while read -r commit run; do
    if [[ -n $commit && -z ${failed[$commit]:-} ]]; then failed[$commit]=$run; fi
  done <<< "$answer"
else
  echo "::warning::This workflow's failed runs on main could not be read, so only a whole pass can move the inventory's base." >&2
fi
while read -r commit; do
  [[ $commit != "$proved" ]] || found "$commit" 'no newer pass of the inventory step was found'
  run=${failed[$commit]:-}
  if [[ $commit != "$passed" && -z $run ]] || ! counts "$commit"; then continue; fi
  [[ $commit != "$passed" ]] || found "$commit" 'its whole run passed'
  if step=$(gh api "$runs/runs/$run/jobs?per_page=100" --jq '.jobs[] | select(.name == "select") | .steps[]
       | select(.name == "Check test inventory against the comparison base") | .conclusion') &&
     [[ $step == success ]]; then
    found "$commit" "run $run passed the inventory step"
  fi
done <<< "$history"
echo "::error::$before has no first-parent ancestor whose test inventory passed." >&2
exit 1
