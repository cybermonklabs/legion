#!/usr/bin/env bash
# Tests for `check-claude-code-pin.sh`: each Claude Code pin, .claude-code-pin and the worker
# image's lockfile, names a release the bridge's coverage list holds, and the list is one the
# bridge's reader takes. The case that matters is a pin moved alone to a release the list lacks,
# in each of the files it is read from; the control is that same move with the release added to
# the list, which passes.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script into it, so the script under test is the file CI runs.
#
# Run from anywhere: .github/scripts/check-claude-code-pin.test.sh
# CI runs it as //.github/scripts:check_claude_code_pin_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-claude-code-pin.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh disable=SC1091 # followed under shellcheck -x
source "$script_dir/test-lib.sh"

list=packages/daemon/internal/claudebridge/coverage-versions.json
lock=packages/daemon/docker/claude-code/package-lock.json

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/packages/daemon/internal/claudebridge" "$root/packages/daemon/docker/claude-code"
  ln -s "$check_script" "$root/.github/scripts/check-claude-code-pin.sh"
  echo 2.1.311 > "$root/.claude-code-pin"
  cat > "$root/$list" <<'JSON'
{
  "2.1.310": { "client_factory_calls": 11 },
  "2.1.311": { "client_factory_calls": 11 }
}
JSON
  cat > "$root/$lock" <<'JSON'
{
  "name": "legion-worker-claude-code",
  "lockfileVersion": 3,
  "packages": {
    "": { "dependencies": { "@anthropic-ai/claude-code": "2.1.310" } },
    "node_modules/@anthropic-ai/claude-code": { "version": "2.1.310" },
    "node_modules/@anthropic-ai/claude-code-linux-x64": { "version": "2.1.310" }
  }
}
JSON
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-claude-code-pin.sh" 2>&1)
  status=$?
  set -e
}

echo "case: every pin is a listed release"
root=$(fixture green)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it read" \
  "$(contains "$out" "every Claude Code pin is a listed release: .claude-code-pin 2.1.311; $lock (@anthropic-ai/claude-code) 2.1.310; $lock (@anthropic-ai/claude-code-linux-x64) 2.1.310")"

echo "case: .claude-code-pin moved to a release the list lacks"
root=$(fixture pin-moved)
echo 2.1.312 > "$root/.claude-code-pin"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the pin, the release and the remedy" \
  "$(contains "$out" ".claude-code-pin pins Claude Code 2.1.312, which $list does not list (2.1.310, 2.1.311): recovery stays closed on it. Add it to the list in this change")"

echo "case: the worker image's lock moved to a release the list lacks"
root=$(fixture lock-moved)
sed -i 's/"2.1.310" }/"2.1.312" }/g' "$root/$lock"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the locked package" \
  "$(contains "$out" "$lock (@anthropic-ai/claude-code) pins Claude Code 2.1.312")"
check "names the platform package a pod runs" \
  "$(contains "$out" "$lock (@anthropic-ai/claude-code-linux-x64) pins Claude Code 2.1.312")"

echo "case: control: the same move with the release added to the list"
root=$(fixture listed-move)
echo 2.1.312 > "$root/.claude-code-pin"
cat > "$root/$list" <<'JSON'
{
  "2.1.310": { "client_factory_calls": 11 },
  "2.1.311": { "client_factory_calls": 11 },
  "2.1.312": { "client_factory_calls": 12 }
}
JSON
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a pin that is not one release"
root=$(fixture ranged-pin)
echo '^2.1.311' > "$root/.claude-code-pin"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "says the pin is no release" "$(contains "$out" ".claude-code-pin must hold one exact X.Y.Z release")"

echo "case: a lock that does not lock the platform package"
root=$(fixture no-platform)
sed -i '/claude-code-linux-x64/d' "$root/$lock"
sed -i 's/"version": "2.1.310" },/"version": "2.1.310" }/' "$root/$lock"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the missing package" "$(contains "$out" "must lock @anthropic-ai/claude-code-linux-x64 at one exact X.Y.Z release")"

echo "case: a list that is not an object"
root=$(fixture bad-list)
echo '[]' > "$root/$list"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "refuses what it cannot classify" "$(contains "$out" "must map each X.Y.Z release to its client_factory_calls")"

# The bridge's reader (coverage.go, readCoveredVersions) refuses each of these entries, and so
# panics at the start of every legion command; the check refuses each, naming it.
refuses_entry() { # refuses_entry SLUG ENTRY WORDS: the list holds 2.1.310 and ENTRY
  local slug=$1 entry=$2 words=$3
  echo "case: a list holding $entry"
  root=$(fixture "entry-$slug")
  printf '{"2.1.310": {"client_factory_calls": 11}, %s}\n' "$entry" > "$root/$list"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names the entry the reader refuses" "$(contains "$out" "$words")"
}
refuses_entry not-object '"2.1.311": 11' "2.1.311 maps to 11, not an object whose one key is client_factory_calls"
refuses_entry null '"2.1.311": null' "2.1.311 maps to None, not an object whose one key is client_factory_calls"
refuses_entry no-count '"2.1.311": {}' "2.1.311 maps to {}, not an object whose one key is client_factory_calls"
refuses_entry unknown-key '"2.1.311": {"client_factory_calls": 11, "calls": 11}' "2.1.311 maps to .*, not an object whose one key is client_factory_calls"
refuses_entry zero '"2.1.311": {"client_factory_calls": 0}' "2.1.311 has client_factory_calls 0, not a whole number of at least 1"
refuses_entry negative '"2.1.311": {"client_factory_calls": -1}' "2.1.311 has client_factory_calls -1, not a whole number of at least 1"
refuses_entry bool '"2.1.311": {"client_factory_calls": true}' "2.1.311 has client_factory_calls True, not a whole number of at least 1"
refuses_entry fraction '"2.1.311": {"client_factory_calls": 11.0}' "2.1.311 has client_factory_calls 11.0, not a whole number of at least 1"
refuses_entry past-int64 '"2.1.311": {"client_factory_calls": 9223372036854775808}' "2.1.311 has client_factory_calls 9223372036854775808, not a whole number of at least 1"
refuses_entry other-digits '"٢.1.311": {"client_factory_calls": 11}' "٢.1.311 is not an X.Y.Z release"

echo "case: a missing pin file"
root=$(fixture no-pin)
rm "$root/.claude-code-pin"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the missing file" "$(contains "$out" ".claude-code-pin is missing")"

summary "check-claude-code-pin.sh"
