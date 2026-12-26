#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/ci-selection-inputs.py"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
git -C "$work" init -q
git -C "$work" config user.email test@example.com
git -C "$work" config user.name test
mkdir -p "$work/.github/workflows"
printf 'module(name = "fixture")\n' > "$work/MODULE.bazel"
printf 'module example.invalid/repo\n\ngo 1.27.3\n\ntoolchain go1.27.4\n' > "$work/go.mod"
printf 'unchanged\n' > "$work/unrelated.txt"
for workflow in ci.yaml main-cache.yaml docs-site.yaml; do
  printf 'name: %s\n' "$workflow" > "$work/.github/workflows/$workflow"
done
git -C "$work" add -A
git -C "$work" commit -q -m base
base=$(git -C "$work" rev-parse HEAD)

shared_after() {
  printf 'on: push\n' >> "$work/.github/workflows/$1"
  git -C "$work" commit -q -am "change $1"
  (cd "$work" && python3 -B "$script" shared "$base" HEAD)
  git -C "$work" reset -q --hard "$base"
}

echo "case: a change to ci.yaml"
check "names ci.yaml" "$(is "$(shared_after ci.yaml)" .github/workflows/ci.yaml)"

echo "case: a change to main-cache.yaml"
check "names main-cache.yaml" "$(is "$(shared_after main-cache.yaml)" .github/workflows/main-cache.yaml)"

echo "case: a change to a workflow that runs no Bazel test"
check "names nothing" "$(is "$(shared_after docs-site.yaml)" "")"

echo "case: a root go.mod toolchain change"
printf 'module example.invalid/repo\n\ngo 1.27.3\n\ntoolchain go1.27.5\n' > "$work/go.mod"
git -C "$work" commit -q -am "change root Go toolchain"
check "names go.mod" "$(is "$(cd "$work" && python3 -B "$script" shared "$base" HEAD)" go.mod)"
git -C "$work" reset -q --hard "$base"

echo "case: an unrelated file change"
printf 'changed\n' > "$work/unrelated.txt"
git -C "$work" commit -q -am "change unrelated file"
check "names nothing" "$(is "$(cd "$work" && python3 -B "$script" shared "$base" HEAD)" "")"

summary "ci-selection-inputs.py shared"
