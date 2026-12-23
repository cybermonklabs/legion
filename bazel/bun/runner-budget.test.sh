#!/usr/bin/env bash
# Harness for the end of the Bazel test's budget that bazel/bun/runner.sh exports,
# LEGION_BUN_BUDGET_END_MS. Each case runs the runner over an empty runfiles tree, with no install,
# a TEST_TIMEOUT of 60 s unless the case gives another, and a command that prints the end it was
# given, in an environment that holds only what the case names:
#   end            the end is LEGION_TEST_END's seconds, less the 5 s margin;
#   lowered        with LEGION_TEST_END set, a TEST_TIMEOUT lowered as rules_itest's svcinit lowers
#                  it for a service test (by the seconds its servers took to start) gives the same
#                  end as the full one;
#   own start      with no LEGION_TEST_END, the end counts from the runner's start, in whole
#                  seconds, under a date that has no %N, as macOS's has none (it prints `3N` for
#                  `%3N`); the control runs that date;
#   outer refused  a LEGION_DEADLINE_END or a LEGION_BUN_BUDGET_END_MS that is not whole digits is
#                  refused with exit 2 and a line naming the variable and its value.
#
# Run from anywhere: bash bazel/bun/runner-budget.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=$script_dir/runner.sh
real_date=$(command -v date)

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
mkdir -p "$work/srcdir/_main" "$work/nodate"
cat > "$work/nodate/date" <<SH
#!/bin/sh
# A date with no %N: each %<digits>N of an argument is printed as <digits>N.
for arg; do shift; set -- "\$@" "\$(printf '%s' "\$arg" | sed 's/%\([0-9]*\)N/\1N/g')"; done
exec "$real_date" "\$@"
SH
chmod +x "$work/nodate/date"

# run <name> <PATH> [NAME=VALUE...]: the runner, from $work, with only that PATH, the runner's own
# Bazel variables and the variables given; its stdout (the end the command read, or `unset`) in
# $work/<name>.out, its stderr in $work/<name>.err and its status in $work/<name>.status.
run() {
  local name=$1 path=$2 status=0
  shift 2
  mkdir -p "$work/$name.tmp"
  # shellcheck disable=SC2016 # the command's own sh expands the variable, the one the runner gave it
  (cd "$work" && env -i PATH="$path" HOME="$work" TEST_SRCDIR="$work/srcdir" TEST_TMPDIR="$work/$name.tmp" \
    TEST_TIMEOUT=60 "$@" bash "$runner" bun - . -- sh -c 'printf "%s" "${LEGION_BUN_BUDGET_END_MS-unset}"') \
    > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}

echo "case: the end is LEGION_TEST_END, less the margin"
run end "/usr/bin:/bin" LEGION_TEST_END=1060
check "exits 0" "$(is "$(cat "$work/end.status")" 0)"
check "the end is 1060 s less 5 s, in milliseconds" "$(is "$(cat "$work/end.out")" 1055000)"

echo "case: a TEST_TIMEOUT that svcinit lowered by its servers' start does not move the end"
run lowered "/usr/bin:/bin" LEGION_TEST_END=1060 TEST_TIMEOUT=51
check "exits 0" "$(is "$(cat "$work/lowered.status")" 0)"
check "with TEST_TIMEOUT=51 the end is still 1060 s less 5 s: $(cat "$work/lowered.out")" "$(is "$(cat "$work/lowered.out")" 1055000)"

echo "case: with no LEGION_TEST_END, the end counts from the runner's start, under a date with no %N"
check "the control: the stand-in date prints 3N for %3N" "$([[ $("$work/nodate/date" +%s%3N) =~ ^[0-9]+3N$ ]] && echo true || echo false)"
before=$(date +%s)
run own-start "$work/nodate:/usr/bin:/bin"
after=$(date +%s)
ended=$(cat "$work/own-start.out")
check "exits 0" "$(is "$(cat "$work/own-start.status")" 0)"
check "the end is the runner's start in whole seconds plus 55 s ($before to $after): $ended" \
  "$([[ $ended =~ ^[0-9]+$ ]] && ((before * 1000 + 55000 <= ended && ended <= after * 1000 + 55000)) && echo true || echo false)"

echo "case: an outer end that is not whole digits is refused"
run outer-deadline "/usr/bin:/bin" LEGION_TEST_END=1060 LEGION_DEADLINE_END=soon
check "LEGION_DEADLINE_END=soon: exits 2" "$(is "$(cat "$work/outer-deadline.status")" 2)"
check "LEGION_DEADLINE_END=soon: says so" \
  "$(is "$(cat "$work/outer-deadline.err")" "runner.sh: LEGION_DEADLINE_END is soon, not a whole number")"
run outer-budget "/usr/bin:/bin" LEGION_TEST_END=1060 LEGION_BUN_BUDGET_END_MS=1.5
check "LEGION_BUN_BUDGET_END_MS=1.5: exits 2" "$(is "$(cat "$work/outer-budget.status")" 2)"
check "LEGION_BUN_BUDGET_END_MS=1.5: says so" \
  "$(is "$(cat "$work/outer-budget.err")" "runner.sh: LEGION_BUN_BUDGET_END_MS is 1.5, not a whole number")"

summary "runner.sh's budget end"
