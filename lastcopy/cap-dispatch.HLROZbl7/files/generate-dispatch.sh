#!/usr/bin/env bash
set -euo pipefail

scratch=/work/.tmp/cap-dispatch.HLROZbl7
sources=$scratch/sources
out=/work/.tmp/cap-stack.X6LKC1GY
prototype=/work/infra9347/reviews/rev13379-31010bc9/fix-prototype.diff
implementation=go/tools/bzltestutil/casecap.go
regression=go/tools/bzltestutil/casecap_test.go
main_tree=$(git -C "$sources/main" write-tree)
parallel_tree=$(git -C "$sources/parallel" write-tree)
old_tree=$(git -C "$sources/generate" write-tree)
test "$(git -C "$sources/red" write-tree)" = "$old_tree"
test "$(git -C "$sources/repeat" write-tree)" = "$old_tree"

source_diff() {
  GIT_ALTERNATE_OBJECT_DIRECTORIES="$sources/main/.git/objects:$sources/parallel/.git/objects" \
    git -C "$sources/generate" diff "$@"
}
source_diff "$main_tree" "$parallel_tree" > "$scratch/main-to-parallel.diff"
source_diff "$parallel_tree" "$old_tree" > "$scratch/parallel-to-dispatch.diff"
printf 'Source changes: current main to #13417\n'
git apply --numstat -p1 "$scratch/main-to-parallel.diff"
printf 'Source changes: #13417 to historical #13379\n'
git apply --numstat -p1 "$scratch/parallel-to-dispatch.diff"

git -C "$sources/red" apply --index --check -p1 --include="$regression" "$prototype"
git -C "$sources/red" apply --index -p1 --include="$regression" "$prototype"
git -C "$sources/red" diff --cached "$old_tree" > "$scratch/dispatch-red.patch"
test "$(git -C "$sources/red" diff --cached --name-only "$old_tree")" = "$regression"
printf 'Regression-only patch:\n'
git -C "$sources/red" diff --cached --numstat "$old_tree"
git -C "$sources/generate" apply --index --check -p1 "$scratch/dispatch-red.patch"
if git -C "$sources/apply-check" apply --index --check -p1 "$scratch/dispatch-red.patch"; then
  printf >&2 'Wrong-base control unexpectedly accepted the test-only patch.\n'
  exit 1
fi
printf 'Wrong-base control rejected the test-only patch.\n'

for variant in generate repeat; do
  dir=$sources/$variant
  git -C "$dir" apply --index --check -p1 "$prototype"
  git -C "$dir" apply --index -p1 "$prototype"
  git -C "$dir" diff --cached > "$scratch/$variant.patch"
done
cmp "$scratch/generate.patch" "$scratch/repeat.patch"
printf 'cmp: independent generated patches are identical.\n'
cmp "$sources/red/$regression" "$sources/generate/$regression"
printf 'cmp: red and green use the same regression source.\n'
printf 'Source changes from historical #13379:\n'
git -C "$sources/generate" diff --cached "$old_tree"

for variant in generate repeat; do
  git -C "$sources/apply-check" apply --index --check --verbose -p1 "$scratch/$variant.patch"
  printf 'Apply check passed: %s.patch\n' "$variant"
done

git -C "$sources/apply-check" apply --index -p1 "$scratch/generate.patch"
test "$(git -C "$sources/apply-check" write-tree)" = "$(git -C "$sources/generate" write-tree)"
printf 'Applied patch recreates the generator source tree.\n'

install -m 0644 "$scratch/generate.patch" "$out/dispatch.patch"
install -m 0644 "$scratch/repeat.patch" "$out/dispatch.repeat.patch"
install -m 0644 "$scratch/dispatch-red.patch" "$out/dispatch-red.patch"
cmp "$out/dispatch.patch" "$out/dispatch.repeat.patch"
sha256sum "$out/dispatch.patch" "$out/dispatch.repeat.patch" "$out/dispatch-red.patch"
