#!/usr/bin/env bash
# Tests for `ci-selection-inputs.py shared`: a change to a workflow that runs the tests, ci.yaml or
# main-cache.yaml, selects every target, and a change to another workflow does not.
#
# Each case commits one change in a miniature repository and runs the real script there.
#
# Run from anywhere: .github/scripts/ci-selection-inputs.test.sh
# CI runs it as the Bazel test //:ci_selection_inputs_test.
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
mkdir -p "$work/tools/moves/registry"
printf '#!/usr/bin/env python3\n' > "$work/tools/moves/registry/stage-inputs.py"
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

echo "case: a change to the registry test's archive producer"
printf '# stage the registry\n' >> "$work/tools/moves/registry/stage-inputs.py"
git -C "$work" commit -q -am 'change registry staging'
check "does not widen the registry graph selection to all targets" \
  "$(is "$(cd "$work" && python3 -B "$script" shared "$base" HEAD)" "")"

summary "ci-selection-inputs.py shared"
