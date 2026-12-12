#!/usr/bin/env bash
# Harness for bazel/go/wrapper.sh, the runner of a tagged or checked Go wrapper's public test,
# over a stand-in inner test, a stand-in tagged-tests and stand-in checks:
#   tagged          the inner runs with -test.run <the names tagged-tests printed> before its own
#                   arguments, and tagged-tests is asked about the tag and the package;
#   tagged refusal  a refusal of tagged-tests fails the test, and the inner never runs;
#   check passes    the inner's stdout and stderr are kept as they were and saved to inner.log of
#                   the undeclared outputs, and the check runs over that log with the inner's
#                   arguments;
#   failing check   the inner passes and its check fails: the test fails with the check's status,
#                   naming the check;
#   inner fails     the test fails with the inner's status, and the check never runs;
#   deadline        under bazel/sh/deadline.sh, a check that hangs after the inner passed is
#                   stopped at the deadline, which bounds the inner and the check together;
#   plain           with no option the inner runs with its arguments alone;
#   usage           no inner is refused.
#
# Run from anywhere: bash bazel/go/wrapper.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/wrapper.sh
deadline=$(cd "$script_dir/../sh" && pwd)/deadline.sh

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

# The stand-in inner test: each argument on a line of its own on stdout, one line on stderr, then
# the status $INNER_STATUS (0 by default).
cat > "$work/inner" <<'SH'
#!/usr/bin/env bash
printf 'arg: %s\n' "$@"
echo "inner stderr" >&2
exit "${INNER_STATUS:-0}"
SH
# The stand-in tagged-tests: its arguments in $work/tagged.args; the pattern of two tests, or with
# TAGGED_REFUSES a refusal.
cat > "$work/tagged-tests" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > '$work/tagged.args'
if [ -n "\${TAGGED_REFUSES:-}" ]; then
  echo "tagged-tests: pkg: no tests constrained by //go:build smoke alone" >&2
  exit 1
fi
echo '^(TestAlpha|TestZulu)\$'
SH
# The stand-in check: its arguments in $work/check.args and the log it was given in
# $work/check.log, then the status $CHECK_STATUS (0 by default); with CHECK_HANGS it hangs first.
cat > "$work/check" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > '$work/check.args'
cp "\$1" '$work/check.log'
[ -z "\${CHECK_HANGS:-}" ] || sleep 30
exit "\${CHECK_STATUS:-0}"
SH
chmod +x "$work/inner" "$work/tagged-tests" "$work/check"

# run <name> <command>...: runs the command with the undeclared outputs at $work/<name>.outputs,
# its stdout in $work/<name>.out, its stderr in $work/<name>.err and its status in
# $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  rm -f "$work/check.args" "$work/check.log" "$work/tagged.args"
  mkdir -p "$work/$name.outputs"
  TEST_UNDECLARED_OUTPUTS_DIR=$work/$name.outputs "$@" > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}
lines() { paste -sd ' ' - < "$1"; }

echo "tagged"
run tagged "$wrapper" --tagged "$work/tagged-tests" smoke packages/x "$work/inner" -test.v
check "it passes" "$(is "$(cat "$work/tagged.status")" 0)"
check "tagged-tests is asked about the tag and the package" "$(is "$(lines "$work/tagged.args")" "--tag smoke packages/x")"
check "the inner runs the tag's tests, then its own arguments" \
  "$(is "$(grep '^arg: ' "$work/tagged.out" | paste -sd ' ' -)" 'arg: -test.run arg: ^(TestAlpha|TestZulu)$ arg: -test.v')"

echo "tagged refusal"
TAGGED_REFUSES=1 run refused "$wrapper" --tagged "$work/tagged-tests" smoke packages/x "$work/inner"
check "it fails" "$(is "$(cat "$work/refused.status")" 1)"
check "the refusal is shown" "$(contains "$(cat "$work/refused.err")" "no tests constrained by //go:build smoke alone")"
check "it says no test ran" "$(contains "$(cat "$work/refused.err")" "so no test ran")"
check "the inner never ran" "$(is "$(cat "$work/refused.out")" "")"

echo "check passes"
run checked "$wrapper" --check "$work/check" "$work/inner" -test.run '^TestOne$'
check "it passes" "$(is "$(cat "$work/checked.status")" 0)"
check "the inner's stdout is kept" "$(contains "$(cat "$work/checked.out")" '^arg: -test.run$')"
check "the inner's output, stderr too, is saved to inner.log" \
  "$(is "$(grep -c 'arg: \|inner stderr' "$work/checked.outputs/inner.log")" 3)"
check "the check gets the log, then the inner's arguments" \
  "$(is "$(lines "$work/check.args")" "$work/checked.outputs/inner.log -test.run ^TestOne\$")"
check "the check read the whole log" "$(contains "$(cat "$work/check.log")" 'inner stderr')"

echo "failing check"
CHECK_STATUS=3 run failing "$wrapper" --check "$work/check" "$work/inner"
check "it fails with the check's status" "$(is "$(cat "$work/failing.status")" 3)"
check "it names the check" "$(contains "$(cat "$work/failing.err")" "its check $work/check failed (status 3)")"

echo "inner fails"
INNER_STATUS=5 run inner_fails "$wrapper" --check "$work/check" "$work/inner"
check "it fails with the inner's status" "$(is "$(cat "$work/inner_fails.status")" 5)"
check "the check never ran" "$( [ ! -e "$work/check.args" ] && echo true || echo false)"

echo "deadline"
start=$SECONDS
CHECK_HANGS=1 run deadline "$deadline" 2 "$wrapper" --check "$work/check" "$work/inner"
check "it fails with timeout's status" "$(is "$(cat "$work/deadline.status")" 124)"
check "the inner had passed and the check had started" "$( [ -e "$work/check.args" ] && echo true || echo false)"
check "it names the deadline" "$(contains "$(cat "$work/deadline.err")" "ran past its deadline of 2 s")"
check "it stopped at the deadline, not after the hang" "$( [ $((SECONDS - start)) -lt 10 ] && echo true || echo false)"

echo "plain"
run plain "$wrapper" "$work/inner" -test.v
check "it passes" "$(is "$(cat "$work/plain.status")" 0)"
check "the inner runs with its arguments alone" "$(is "$(grep '^arg: ' "$work/plain.out" | paste -sd ' ' -)" 'arg: -test.v')"

echo "usage"
run usage "$wrapper" --check "$work/check"
check "no inner is refused" "$(is "$(cat "$work/usage.status")" 2)"

summary "wrapper.sh names a tag's tests before the inner runs, and runs a check over the output of an inner that passed"
