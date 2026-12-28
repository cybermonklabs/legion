#!/usr/bin/env bash
set -euo pipefail
base=$1
squash=$2
clock=459594208370b26f5612a66b392cef2b341a69d7
fixed=85be758d2e4e70a21959f679d960d6629a376a79
patch=patches/rules_go-case-cap.patch
guide=docs/testing/running-tests-with-bazel.md
[[ $(git rev-parse HEAD) = "$fixed" ]]
[[ -z $(git status --porcelain) ]]
git merge-base --is-ancestor "$squash" "$base"
git diff --exit-code "$clock" "$base" -- "$patch" "$guide"
status=0
git merge --no-commit --no-ff "$base" || status=$?
[[ $status == 0 || $status == 1 ]]
[[ $(git rev-parse MERGE_HEAD) = "$base" ]]
if [[ $status == 1 ]]; then
  expected=$(printf '%s\n' "$guide" "$patch")
  if [[ $(git diff --name-only --diff-filter=U) != "$expected" ]]; then
    git diff --name-only --diff-filter=U >&2
    exit 1
  fi
  git restore --source="$fixed" --staged --worktree -- "$guide" "$patch"
fi
[[ -z $(git diff --name-only --diff-filter=U) ]]
git diff --cached --exit-code "$fixed" -- "$patch" "$guide"
git diff --cached --exit-code "$base" -- bazel/test-case-exceptions.tsv bazel/test-size-exceptions.tsv bazel/casecap/fragments .bazelrc
printf 'Resolved merge with actual main %s; candidate tree %s\n' "$base" "$(git write-tree)"
git diff --cached --name-status "$base"
