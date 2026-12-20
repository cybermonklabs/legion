#!/usr/bin/env bash
# Under deadline.sh, the Go wrapper keeps a checked inner's output after TERM and gives the inner
# the seconds left after its runner's work. An expired deadline gives 1 s, never 0.
# At the deadline a checked inner can ignore TERM and write a goroutine dump before it exits;
# the dump must still reach the test output and inner.log, while the inner's child stops.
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

# The inner reports the timeout it reads.
cat > "$work/inner" <<'SH'
#!/usr/bin/env bash
echo "timeout: ${TEST_TIMEOUT:-unset}"
SH
# A checked inner may ignore TERM and write its failure before it exits.
cat > "$work/late-inner" <<SH
#!/usr/bin/env bash
sleep 30 > /dev/null 2>&1 &
echo \$! > '$work/late.child'
trap '' TERM
echo "inner started"
sleep 4
echo "goroutine 1 [running]: the inner's own alarm"
exit 2
SH
cat > "$work/check" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > '$work/check.args'
SH
chmod +x "$work/inner" "$work/late-inner" "$work/check"

# run <name> <command>...: runs the command with the undeclared outputs at $work/<name>.outputs,
# its stdout in $work/<name>.out, its stderr in $work/<name>.err and its status in
# $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  rm -f "$work/check.args"
  mkdir -p "$work/$name.outputs"
  TEST_UNDECLARED_OUTPUTS_DIR=$work/$name.outputs "$@" > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}
# timeout_of <name>: the TEST_TIMEOUT the stand-in inner of run <name> read.
timeout_of() { sed -n 's/^timeout: //p' "$work/$1.out"; }
# gone <pid>: true once the process has exited (a zombie not yet reaped counts), within 5 s.
gone() {
  local pid=$1 state
  for _ in $(seq 50); do
    kill -0 "$pid" 2> /dev/null || { echo true; return; }
    state=$(awk '{ print $3 }' "/proc/$pid/stat" 2> /dev/null || true)
    [ "$state" != Z ] || { echo true; return; }
    sleep 0.1
  done
  echo false
}

echo "TERM at the deadline"
start=$SECONDS
run late "$deadline" 2 "$wrapper" --check "$work/check" "$work/late-inner"
check "it fails with timeout's status" "$(is "$(cat "$work/late.status")" 124)"
check "it names the deadline" "$(contains "$(cat "$work/late.err")" "ran past its deadline of 2 s")"
check "inner.log holds what the inner wrote before the TERM" "$(contains "$(cat "$work/late.outputs/inner.log")" '^inner started$')"
check "inner.log holds what the inner wrote after the TERM" "$(contains "$(cat "$work/late.outputs/inner.log")" '^goroutine 1 \[running\]')"
check "so does the test's output" "$(contains "$(cat "$work/late.out")" '^goroutine 1 \[running\]')"
check "the process the inner started stopped at the TERM" "$(gone "$(cat "$work/late.child")")"
check "the check never ran" "$( [ ! -e "$work/check.args" ] && echo true || echo false)"
check "it ended once the inner ended, not at the KILL" "$( [ $((SECONDS - start)) -lt 10 ] && echo true || echo false)"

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

summary "wrapper.sh keeps output after TERM and gives the inner test the seconds left of its deadline"
