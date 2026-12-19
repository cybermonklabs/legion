#!/usr/bin/env bash
# Harness for bazel/sh/checkout.sh's change-range file (LEGION_CHANGE_RANGE_FILE), which carries a
# CI leg's change base and tested commit to a test when it runs, outside its action key. Each case
# runs checkout.sh from a scratch checkout, as a step_test runs it:
#   from the file   each variable the file names reaches the command, and a ${LEGION_BASE_SHA}
#                   argument expands to the file's value;
#   environment     without the file, a variable the test's environment holds (--test_env, a
#                   local run) is the command's; beside the file, any of the range's variables in
#                   the environment fails the run, naming it, so such a --test_env cannot reach CI;
#   no variable     with no LEGION_CHANGE_RANGE_FILE nothing is set, and a ${LEGION_BASE_SHA}
#                   argument fails, naming the variable;
#   refused         a file that does not exist, and a line of another variable, fail by name.
#
# Run from anywhere: bash bazel/sh/checkout.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checkout=$script_dir/checkout.sh

# The reporter of .github/scripts/test-lib.sh, which only the harnesses of //bazel may hold.
PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -q -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# A checkout, found as checkout.sh finds one: through the .bazelversion runfile's link.
mkdir -p "$work/root" "$work/runfiles/_main"
printf '8.9.0\n' > "$work/root/.bazelversion"
ln -s "$work/root/.bazelversion" "$work/runfiles/_main/.bazelversion"
base=1111111111111111111111111111111111111111
head=2222222222222222222222222222222222222222
printf 'REGISTRY_HEAD_SHA=%s\nLEGION_BASE_SHA=%s\nREGISTRY_BASE_SHA=%s\n' "$head" "$base" "$base" > "$work/range.env"

# step <env assignment>... -- <command>...: checkout.sh -- <command> from the scratch checkout,
# with none of the range's variables in its environment but those the case assigns.
step() {
  local assignments=()
  while [ "$1" != -- ]; do
    assignments+=("$1")
    shift
  done
  shift
  status=0
  out=$(env -u LEGION_CHANGE_RANGE_FILE -u LEGION_BASE_SHA -u REGISTRY_BASE_SHA -u REGISTRY_HEAD_SHA \
    TEST_SRCDIR="$work/runfiles" TEST_TMPDIR="$work" "${assignments[@]}" bash "$checkout" -- "$@" 2>&1) || status=$?
}

echo "case: from the file"
# shellcheck disable=SC2016 # the command's own expansion, in the child shell
step LEGION_CHANGE_RANGE_FILE="$work/range.env" -- sh -c 'printf "%s %s %s" "$LEGION_BASE_SHA" "$REGISTRY_BASE_SHA" "$REGISTRY_HEAD_SHA"'
check "exits 0" "$(is "$status" 0)"
check "the command reads the base and the head from the file" "$(is "$out" "$base $base $head")"
# shellcheck disable=SC2016 # checkout.sh's own ${NAME} argument, which it expands
step LEGION_CHANGE_RANGE_FILE="$work/range.env" -- echo --base '${LEGION_BASE_SHA}'
check "an argument names the file's base" "$(is "$out" "--base $base")"

echo "case: environment"
# shellcheck disable=SC2016 # the command's own expansion, in the child shell
step LEGION_BASE_SHA=fromenv -- sh -c 'printf "%s" "$LEGION_BASE_SHA"'
check "without the file, the environment's base is the command's" "$(is "$out" fromenv)"
for name in LEGION_BASE_SHA REGISTRY_BASE_SHA REGISTRY_HEAD_SHA; do
  step LEGION_CHANGE_RANGE_FILE="$work/range.env" "$name=fromenv" -- true
  check "$name in the environment beside the file exits 2" "$(is "$status" 2)"
  check "and names it" "$(contains "$out" "the environment holds $name beside the change-range file $work/range.env")"
done
# An empty value is a value: Bazel's --test_env=NAME= sets it.
step LEGION_CHANGE_RANGE_FILE="$work/range.env" LEGION_BASE_SHA= -- true
check "an empty LEGION_BASE_SHA beside the file exits 2 too" "$(is "$status" 2)"

echo "case: no variable"
step -- sh -c 'printf "%s" "${LEGION_BASE_SHA-unset}"'
check "nothing is set" "$(is "$out" unset)"
# shellcheck disable=SC2016 # checkout.sh's own ${NAME} argument, which it expands
step -- echo '${LEGION_BASE_SHA}'
check "an argument that names the base fails" "$(is "$status" 2)"
check "and names the variable" "$(contains "$out" "checkout.sh: LEGION_BASE_SHA is not set")"

echo "case: refused"
step LEGION_CHANGE_RANGE_FILE="$work/missing.env" -- true
check "a missing file exits 2" "$(is "$status" 2)"
check "and names it" "$(contains "$out" "LEGION_CHANGE_RANGE_FILE names $work/missing.env, which is no file")"
printf 'LEGION_BASE_SHA=%s\nGITHUB_SHA=%s\n' "$base" "$head" > "$work/other.env"
step LEGION_CHANGE_RANGE_FILE="$work/other.env" -- true
check "a line of another variable exits 2" "$(is "$status" 2)"
check "and names the line" "$(contains "$out" "holds the line \"GITHUB_SHA=$head\"")"

summary "checkout.sh reads a CI leg's change range from its file when the test runs"
