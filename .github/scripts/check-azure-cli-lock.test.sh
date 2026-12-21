#!/usr/bin/env bash
# Tests PEP 503 distribution-name normalization in `check-azure-cli-lock.sh`.
# The fixture copies the worker image's requirements and lock, then changes only the input's
# spelling, so equivalent names must still match the lock's pin.
#
# Run from anywhere: .github/scripts/check-azure-cli-lock.test.sh
# CI runs it as //.github/scripts:check_azure_cli_lock_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-azure-cli-lock.sh"
repo_root=$(cd "$script_dir/../.." && pwd)
lock_dir=packages/daemon/docker/azure-cli
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/$lock_dir"
  ln -s "$check_script" "$root/.github/scripts/check-azure-cli-lock.sh"
  cp "$repo_root/$lock_dir/requirements.in" "$repo_root/$lock_dir/requirements.txt" "$root/$lock_dir/" &&
    chmod u+w "$root/$lock_dir/requirements.in" "$root/$lock_dir/requirements.txt" || return 1
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-azure-cli-lock.sh" 2>&1)
  status=$?
  set -e
}

# error_lines: how many ::error file= lines the run printed.
error_lines() { grep -c '^::error file=' <<<"$out" || true; }

echo "case: a name the lock spells otherwise, the same name by PEP 503"
root=$(fixture normalised-name)
sed -i 's/^azure-cli==/Azure_CLI==/' "$root/$lock_dir/requirements.in"
run_check "$root"
check "Azure_CLI==<the lock's version> passes" "$(is "$status" 0)"
check "  with no ::error line" "$(is "$(error_lines)" 0)"

summary "check-azure-cli-lock.sh"
