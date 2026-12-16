#!/usr/bin/env bash
# Tests for runner-tool-shims.sh, the guard that keeps a named runner tool out of the result of a
# test whose key does not hold it:
#   - the printed runtime.bazelrc line puts the shim directory first on the PATH it ran with;
#   - a shim is written for each named program on PATH, and none for one that is not there nor
#     for a program of no named tool;
#   - a shim runs the real program, with its arguments and exit status, where the test inherits
#     the tool's variable (npm's is node's), or where TEST_TARGET is a line of the external list;
#   - else it exits 127 naming the test, the program and the variable, and runs nothing; a test
#     that inherits another tool's variable is refused all the same, and so is a label that only
#     begins like an external one;
#   - a shim directory already on PATH, a missing list and the usage are refused.
#
# Run from anywhere: .github/scripts/runner-tool-shims.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The script reads the list beside it in the tree, so it runs from a copy of that layout.
root=$work/root
mkdir -p "$root/.github/scripts" "$root/tools/bazelci/runtimeinputs"
cp "$script_dir/runner-tool-shims.sh" "$root/.github/scripts/"
cp "$script_dir/../../tools/bazelci/runtimeinputs/named_runner_tools.txt" "$root/tools/bazelci/runtimeinputs/"
check "the list holds node with npm, and gh" \
  "$(is "$(grep -E '^(node|gh) ' "$root/tools/bazelci/runtimeinputs/named_runner_tools.txt")" "gh gh
node node npm")"

# The runner's programs: node, npm and gh print their name, arguments and one variable, and exit
# with $FAKE_EXIT; yq, helm, docker and pulumi are not on this PATH; jq is no named program. The
# rest of the PATH holds only what the script and the shims run, so no program of this machine's
# own PATH stands in for a named one.
bin=$work/bin
mkdir -p "$bin" "$work/sys"
for program in node npm gh jq; do
  # shellcheck disable=SC2016 # the fake program expands $* and MARKER when it runs
  printf '#!/usr/bin/env bash\necho "%s ran: $* (marker ${MARKER:-})"\nexit "${FAKE_EXIT:-0}"\n' "$program" > "$bin/$program"
  chmod +x "$bin/$program"
done
for program in bash env grep mkdir chmod dirname; do
  ln -s "$(type -P "$program")" "$work/sys/$program"
done
base_path="$bin:$work/sys"
shims=$work/shims
printf '%s\n' //pkg:external_test > "$work/external.txt"

status=0
line=$(PATH=$base_path bash "$root/.github/scripts/runner-tool-shims.sh" "$shims" "$work/external.txt" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "prints one runtime.bazelrc line, the shims first on the PATH it ran with" \
  "$(is "$line" "test:ci --test_env=PATH=$shims:$base_path")"
check "writes a shim for node, npm and gh, the named programs on PATH, and no other" \
  "$(is "$(find "$shims" -mindepth 1 -printf '%f\n' | sort | paste -sd ' ' -)" "gh node npm")"

# shim <program> [VAR=value...] -- <args>: runs the shim with the test's PATH and environment.
shim() {
  local program=$1
  shift
  status=0
  out=$(env -i PATH="$shims:$base_path" MARKER=kept "$@" "$shims/$program" one "two words" 2> "$work/err") || status=$?
  err=$(< "$work/err")
}

shim node LEGION_RUNNER_TOOL_NODE=v1:sha256:abc TEST_TARGET=//pkg:node_test
check "a test that inherits LEGION_RUNNER_TOOL_NODE runs the real node, with its arguments and environment" \
  "$(is "$out|$status" "node ran: one two words (marker kept)|0")"
shim npm LEGION_RUNNER_TOOL_NODE=v1:sha256:abc FAKE_EXIT=3
check "npm runs under node's variable and keeps the real program's exit status" "$(is "$out|$status" "npm ran: one two words (marker kept)|3")"
shim gh TEST_TARGET=//pkg:external_test
check "an external test runs the real gh without the variable" "$(is "$out|$status" "gh ran: one two words (marker kept)|0")"

shim node TEST_TARGET=//pkg:cached_test
check "a test that does not inherit the variable is refused with 127" "$(is "$status" 127)"
check "and runs nothing" "$(is "$out" "")"
check "the refusal names the test, the program and the variable" \
  "$(contains "$err" "runner-tool-shims: //pkg:cached_test runs the runner's node, whose bytes its key does not hold: add LEGION_RUNNER_TOOL_NODE to its env_inherit")"
shim gh LEGION_RUNNER_TOOL_NODE=v1:sha256:abc TEST_TARGET=//pkg:node_test
check "another tool's variable does not admit gh" "$(is "$status" 127)"
check "and names gh's" "$(contains "$err" "add LEGION_RUNNER_TOOL_GH to its env_inherit")"
shim gh TEST_TARGET=//pkg:external
check "a label that only begins like an external test's is refused" "$(is "$status" 127)"
shim node LEGION_RUNNER_TOOL_NODE=
check "an empty variable is refused" "$(is "$status" 127)"
check "a refusal with no TEST_TARGET still says what ran" "$(contains "$err" "a test runs the runner's node")"

status=0
PATH="$shims:$base_path" bash "$root/.github/scripts/runner-tool-shims.sh" "$shims" > /dev/null 2> "$work/err" || status=$?
check "a shim directory already on PATH is refused" "$(is "$status" 1)"
check "and named" "$(contains "$(< "$work/err")" "$shims is on PATH already")"

status=0
rm "$root/tools/bazelci/runtimeinputs/named_runner_tools.txt"
PATH=$base_path bash "$root/.github/scripts/runner-tool-shims.sh" "$work/other" > /dev/null 2> "$work/err" || status=$?
check "a missing list fails" "$(is "$status" 1)"
check "naming it" "$(contains "$(< "$work/err")" "no list of named runner tools")"

for usage in "" "a b c"; do
  status=0
  # shellcheck disable=SC2086 # each word is one argument
  PATH=$base_path bash "$root/.github/scripts/runner-tool-shims.sh" $usage > /dev/null 2>&1 || status=$?
  check "usage '$usage' exits 2" "$(is "$status" 2)"
done

summary "runner-tool-shims.sh admits a named tool only to a test that inherits its identity or is external"
