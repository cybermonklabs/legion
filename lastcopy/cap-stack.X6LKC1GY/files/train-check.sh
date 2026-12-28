#!/usr/bin/env bash
set -euo pipefail
base=$1
clock=$2
dispatch=$3
clock_tree=$(git merge-tree --write-tree --name-only "$base" "$clock")
printf 'Clock %s clean on main %s, tree %s\n' "$clock" "$base" "$clock_tree"
dispatch_tree=$(git merge-tree --write-tree --name-only "$base" "$dispatch")
printf 'Dispatch %s clean on main %s, tree %s\n' "$dispatch" "$base" "$dispatch_tree"
squash=$(git commit-tree "$clock_tree" -p "$base" -m 'Synthetic squash of PR #13417 for train verification')
printf 'Synthetic #13417 squash %s of tree %s onto %s\n' "$squash" "$clock_tree" "$base"
status=0
ordinary=$(git merge-tree --write-tree --name-only "$squash" "$dispatch") || status=$?
printf 'Sequential squash simulation exit %s:\n%s\n' "$status" "$ordinary"
stack_status=0
stacked=$(git merge-tree --write-tree --name-only --merge-base="$clock" "$squash" "$dispatch") || stack_status=$?
printf 'Explicit stacked train simulation exit %s:\n%s\n' "$stack_status" "$stacked"
[[ $status -le 1 && $stack_status -le 1 ]]
