#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/cap-stack.X6LKC1GY
repo=/work/src/legion
src=$root/budget-safe
baseline_main=${1:-39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc}
registry=/work/.tmp/parallel-clock.HqVWQ9UD/module_dot_bazel_version.patch
archive=$root/rules_go-v0.65.0.zip
old_patch=$root/dispatch.patch
paths=(go/tools/bzltestutil/casecap.go go/tools/bzltestutil/casecap_test.go)
scratch=$(mktemp -d "$root/regen-budget-safe.XXXXXXXX")
old_tree=$(git -C /work/.tmp/cap-dispatch.HLROZbl7/sources/generate write-tree)
git -C "$src" diff --check "$old_tree" -- "${paths[@]}"
git -C "$src" diff --binary --output="$scratch/source-delta.patch" "$old_tree" -- "${paths[@]}"
[[ -s $scratch/source-delta.patch ]]
printf '%s  %s\n' d4a6e93dc63944172bc3b915a11bfa8d7391c9f1fdc11d7e43724f497617f0e5 "$archive" | sha256sum --check
git -C "$repo" show "$baseline_main:patches/rules_go-action-memory.patch" > "$scratch/action-memory.patch"
base() {
  local dir=$1
  mkdir "$dir"
  unzip -q "$archive" -d "$dir"
  git -C "$dir" init --quiet --template=
  git -C "$dir" apply -p1 "$registry"
  git -C "$dir" apply "$scratch/action-memory.patch"
  git -C "$dir" add -f -A
  git -C "$dir" write-tree
}
for n in first repeat; do
  dir=$scratch/$n
  upstream=$(base "$dir")
  git -C "$dir" apply --index "$old_patch"
  upstream_delta=$(GIT_ALTERNATE_OBJECT_DIRECTORIES=/work/.tmp/cap-dispatch.HLROZbl7/sources/generate/.git/objects \
    git -C "$dir" diff --cached --name-only "$old_tree")
  if [[ $upstream_delta != MODULE.bazel ]]; then
    printf 'Unexpected source differences after applying the old patch: %s\n' "$upstream_delta" >&2
    exit 1
  fi
  git -C "$dir" apply --index --check "$scratch/source-delta.patch"
  git -C "$dir" apply --index "$scratch/source-delta.patch"
  git -C "$dir" -c core.abbrev=7 diff --cached --no-color --output="$scratch/$n.patch" "$upstream"
  [[ -s $scratch/$n.patch ]]
done
cmp "$scratch/first.patch" "$scratch/repeat.patch"
upstream=$(base "$scratch/apply-check")
git -C "$scratch/apply-check" apply --index --check "$scratch/first.patch"
git -C "$scratch/apply-check" apply --index --check "$scratch/repeat.patch"
git -C "$scratch/apply-check" apply --index "$scratch/first.patch"
[[ $(git -C "$scratch/apply-check" write-tree) = "$(git -C "$scratch/first" write-tree)" ]]
if git -C "$scratch/apply-check" apply --index --check "$scratch/repeat.patch" > "$scratch/already-applied.log" 2>&1; then
  echo 'Incorrectly accepted an already patched tree' >&2
  exit 1
fi
install -m 0644 "$scratch/first.patch" "$root/dispatch-budget-safe.patch"
install -m 0644 "$scratch/repeat.patch" "$root/dispatch-budget-safe.repeat.patch"
sha256sum "$root/dispatch-budget-safe.patch" "$root/dispatch-budget-safe.repeat.patch"
printf 'Twice generated; both applied cleanly on pinned prerequisite tree %s. Evidence: %s\n' "$upstream" "$scratch"
