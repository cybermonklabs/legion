#!/usr/bin/env bash
set -euo pipefail
base=$1
head=$2
root=/work/.tmp/cap-stack.X6LKC1GY
scratch=$(mktemp -d "$root/narrowed-cluster.XXXXXXXX")
patch=$scratch/dispatch-clock.patch
git merge-base --is-ancestor "$base" "$head"
expected=$(git rev-parse "$head^{tree}")
git diff --binary --output="$patch" "$base" "$head"
[[ -s $patch ]]
GIT_INDEX_FILE="$scratch/control.index" git read-tree "$head"
if GIT_INDEX_FILE="$scratch/control.index" git apply --cached --check "$patch" > "$scratch/control.log" 2>&1; then
  printf >&2 'Incorrectly accepted a pre-patched tree. Evidence: %s\n' "$scratch"
  exit 1
fi
GIT_INDEX_FILE="$scratch/proof.index" git read-tree "$base"
GIT_INDEX_FILE="$scratch/proof.index" git apply --cached --check "$patch"
GIT_INDEX_FILE="$scratch/proof.index" git apply --cached "$patch"
actual=$(GIT_INDEX_FILE="$scratch/proof.index" git write-tree)
[[ $actual == "$expected" ]]
printf 'Overlay base: %s\nCandidate: %s\nExact result tree: %s\nPatch: ' "$base" "$head" "$actual"
sha256sum "$patch"
