#!/usr/bin/env bash
# Tests for `check-action-pins.sh`'s hold on the job's GITHUB_TOKEN: a setup-go step that reads
# Go from go.dev and does not pass `token: ''` would send that token to go.dev, so the check
# refuses it, whether the step leaves the token out or names the job's own.
#
# Run from anywhere: .github/scripts/check-action-pins.test.sh
# CI runs it as //.github/scripts:check_action_pins_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-action-pins.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

SHA=fbc6f3992d24b796d5a048ff273f7fcc4a7b6c09

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows"
  ln -s "$check_script" "$root/.github/scripts/check-action-pins.sh"
  ln -s "$script_dir/ci_log_command.py" "$root/.github/scripts/ci_log_command.py"
  ln -s "$script_dir/ci-log-command" "$root/.github/scripts/ci-log-command"
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$(cd "$root" && "./.github/scripts/check-action-pins.sh" 2>&1)
  status=$?
  set -e
}

setup_go_workflow() {
  local root=$1 inputs=$2
  {
    printf 'name: CI\non: push\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n'
    printf '      - uses: actions/setup-go@%s # v7.0.0\n' "$SHA"
    if [ -n "$inputs" ]; then printf '        with:\n%s\n' "$inputs"; fi
  } > "$root/.github/workflows/ci.yaml"
}

echo "case: the base URL alone fails, since setup-go would send the job's token to go.dev"
root=$(fixture setup-go-no-token)
setup_go_workflow "$root" "          go-version-file: go.mod
          go-download-base-url: https://go.dev/dl"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the token alone" "$(contains "$out" "ci.yaml:7: 'actions/setup-go@$SHA' lacks token: '' under with:")"

echo "case: the job's token named in place of the empty one fails"
root=$(fixture setup-go-github-token)
setup_go_workflow "$root" "          go-version-file: go.mod
          go-download-base-url: https://go.dev/dl
          token: \${{ github.token }}"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the token" "$(contains "$out" "lacks token: '' under with:")"
check "prints no input value" "$(is "$(contains "$out" 'github.token')" false)"

summary "check-action-pins.sh"
