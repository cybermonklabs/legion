#!/usr/bin/env bash
# Harness for the end of the test's Bazel timeout that bazel/sh/test-path.sh exports,
# LEGION_TEST_END, which bazel/bun/runner.sh ends its budget by. Each case runs the wrapper over a
# bash command that prints the end it was given, in an environment that holds only PATH and what
# the case names: with TEST_TIMEOUT=60 and no LEGION_TEST_END, the test gets whole epoch seconds
# 60 s past the wrapper's run; one already set, a number or empty, reaches the test as it was; and
# with no TEST_TIMEOUT, or one that is not whole digits, none is set.
#
# Run from anywhere: bash bazel/sh/test-path.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/test-path.sh
bash_bin=$(command -v bash)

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
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# run <name> [NAME=VALUE...]: the wrapper, from $work, with PATH=/usr/bin:/bin and the variables
# given, over a test that prints LEGION_TEST_END, or `unset`; its stdout in $work/<name>.out and
# its status in $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  # shellcheck disable=SC2016 # the test's own bash expands the variable, the one the wrapper gave it
  (cd "$work" && env -i PATH=/usr/bin:/bin "$@" "$wrapper" "$bash_bin" -c 'printf "%s" "${LEGION_TEST_END-unset}"') \
    > "$work/$name.out" || status=$?
  echo "$status" > "$work/$name.status"
}

echo "case: the test gets the end of its timeout, and an end already set stays"
before=$(date +%s)
run end TEST_TIMEOUT=60
after=$(date +%s)
ended=$(cat "$work/end.out")
check "exits 0" "$(is "$(cat "$work/end.status")" 0)"
check "the test gets whole epoch seconds 60 s past the wrapper's run ($before to $after): $ended" \
  "$([[ $ended =~ ^[0-9]+$ ]] && ((before + 60 <= ended && ended <= after + 60)) && echo true || echo false)"
run end-set TEST_TIMEOUT=60 LEGION_TEST_END=1798000000
check "an end already set reaches the test as it was" "$(is "$(cat "$work/end-set.out")" 1798000000)"
run end-empty TEST_TIMEOUT=60 LEGION_TEST_END=
check "an empty end reaches the test empty" "$(is "$(cat "$work/end-empty.out")" "")"

echo "case: with no timeout in whole seconds, no end is set"
run no-timeout
check "with no TEST_TIMEOUT: exits 0 and sets none" "$(is "$(cat "$work/no-timeout.status")/$(cat "$work/no-timeout.out")" 0/unset)"
run bad-timeout TEST_TIMEOUT=1m
check "with TEST_TIMEOUT=1m: exits 0 and sets none" "$(is "$(cat "$work/bad-timeout.status")/$(cat "$work/bad-timeout.out")" 0/unset)"

summary "test-path.sh's end"
