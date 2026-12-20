#!/usr/bin/env bash
# Under deadline.sh, the Go wrapper gives its inner test the seconds left after its runner's work.
# Without a deadline it keeps TEST_TIMEOUT; an expired deadline gives 1 s, never 0.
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
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The stand-in inner test: each argument on a line of its own on stdout, the TEST_TIMEOUT it read,
# one line on stderr, then the status $INNER_STATUS (0 by default).
cat > "$work/inner" <<'SH'
#!/usr/bin/env bash
printf 'arg: %s\n' "$@"
echo "timeout: ${TEST_TIMEOUT:-unset}"
echo "inner stderr" >&2
exit "${INNER_STATUS:-0}"
SH
chmod +x "$work/inner"

# run <name> <command>...: runs the command with the undeclared outputs at $work/<name>.outputs,
# its stdout in $work/<name>.out, its stderr in $work/<name>.err and its status in
# $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  mkdir -p "$work/$name.outputs"
  TEST_UNDECLARED_OUTPUTS_DIR=$work/$name.outputs "$@" > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}
# timeout_of <name>: the TEST_TIMEOUT the stand-in inner of run <name> read.
timeout_of() { sed -n 's/^timeout: //p' "$work/$1.out"; }
echo "time spent before the inner"
# A runner that spends 3 s of a deadline of 30 s before it runs wrapper.sh, as
# dispatch-build-test.sh prepares its builds: 30 s less 3 s, less the rounding and one second.
run spent "$deadline" 30 bash -c 'sleep 3; exec "$@"' runner "$wrapper" "$work/inner"
left=$(timeout_of spent)
check "it passes" "$(is "$(cat "$work/spent.status")" 0)"
check "the inner reads the seconds left as TEST_TIMEOUT, 24 to 26 (read $left)" \
  "$( [ "$left" -ge 24 ] && [ "$left" -le 26 ] && echo true || echo false)"
run no_deadline env -u LEGION_DEADLINE_END TEST_TIMEOUT=300 "$wrapper" "$work/inner"
check "with no deadline, the inner reads the TEST_TIMEOUT it was given" "$(is "$(timeout_of no_deadline)" 300)"
run past env LEGION_DEADLINE_END=$(($(date +%s) - 5)) TEST_TIMEOUT=30 "$wrapper" "$work/inner"
check "with the deadline already past, the inner reads 1 s, never 0" "$(is "$(timeout_of past)" 1)"

summary "wrapper.sh gives the inner test the seconds left of its deadline"
