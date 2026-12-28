#!/usr/bin/env bash
set -euo pipefail
repo=$1
old=$2
head=$3
branch=$4
scratch=/work/.tmp/cap-stack.X6LKC1GY
ref=refs/heads/$branch
read_ref() {
  local result
  result=$(git -C "$repo" ls-remote --exit-code origin "$ref")
  test -n "$result"
  printf '%s\n' "${result%%$'\t'*}"
}
[[ $(git -C "$repo" rev-parse HEAD) = "$head" ]]
git -C "$repo" merge-base --is-ancestor "$old" "$head"
[[ $(read_ref) = "$old" ]]
log=$(mktemp "$scratch/push.XXXXXXXX")
if ! git -C "$repo" push origin "$head:$ref" 2>&1 | tee "$log"; then
  [[ $(read_ref) = "$old" ]]
  grep -Eq -- '(^|[^0-9])401([^0-9]|$)' "$log"
  git -C "$repo" push origin "$head:$ref"
fi
actual=$(read_ref)
printf 'Verified remote %s %s\n' "$actual" "$ref"
[[ $actual = "$head" ]]
