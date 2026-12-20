#!/usr/bin/env bash
# Equivalent PEP 503 distribution names must match the same lock pin.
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
  ln -s "$script_dir/ci_log_command.py" "$root/.github/scripts/ci_log_command.py"
  ln -s "$script_dir/ci-log-command" "$root/.github/scripts/ci-log-command"
  cp "$repo_root/$lock_dir/requirements.in" "$repo_root/$lock_dir/requirements.txt" "$root/$lock_dir/"
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-azure-cli-lock.sh" 2>&1)
  status=$?
  set -e
}

error_lines() { grep -c '^::error file=' <<<"$out" || true; }

echo "case: a name the lock spells otherwise, the same name by PEP 503"
root=$(fixture normalised-name)
sed -i 's/^azure-cli==/Azure_CLI==/' "$root/$lock_dir/requirements.in"
run_check "$root"
check "Azure_CLI==<the lock's version> passes" "$(is "$status" 0)"
check "  with no ::error line" "$(is "$(error_lines)" 0)"

summary "check-azure-cli-lock.sh"
