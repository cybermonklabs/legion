#!/usr/bin/env bash
# Harness for bazel/sh/deadline.sh, the hard outer deadline of a test target. Each case runs it
# over a small bash command that stands for a test process:
#   setup hang     the command hangs before its work starts, as a TestMain's setup can, before
#                  Go's own -test.timeout starts: the deadline stops it, names itself, and fails;
#   cleanup hang   the command does its work, then hangs, as a TestMain's cleanup can, with a
#                  process of its own still running: the deadline stops both;
#   clean pass     the command passes inside its deadline: its output and status are kept, the
#                  deadline prints nothing, and the command reads its budget, 5 s short of the
#                  deadline's TERM (at least 1 s), as TEST_TIMEOUT, and the budget's end, in epoch
#                  seconds, as LEGION_DEADLINE_END;
#   own failure    a command that fails inside its deadline keeps its status, and no deadline line;
#   outside TERM   a TERM sent to deadline.sh itself (Bazel's own timeout, a cancelled run) reaches
#                  the command and the processes it started;
#   usage          a deadline that is no whole number of seconds is refused.
#
# Run from anywhere: bash bazel/sh/deadline.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
deadline=$script_dir/deadline.sh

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

# run <name> <deadline.sh argument>...: runs deadline.sh, its stdout in $work/<name>.out, its
# stderr in $work/<name>.err, its status in $work/<name>.status, and how long it took in s in
# $work/<name>.took.
run() {
  local name=$1 status=0 start=$SECONDS
  shift
  "$deadline" "$@" > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
  echo $((SECONDS - start)) > "$work/$name.took"
}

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

deadline_line='ran past its deadline of 2 s'

echo "setup hang"
run setup 2 bash -c 'sleep 30; echo work'
check "it fails with timeout's status" "$(is "$(cat "$work/setup.status")" 124)"
check "it names the deadline it hit" "$(contains "$(cat "$work/setup.err")" "$deadline_line")"
check "the work never started" "$(is "$(cat "$work/setup.out")" "")"
check "it stopped at the deadline, not after the hang" "$( [ "$(cat "$work/setup.took")" -lt 10 ] && echo true || echo false)"

echo "cleanup hang"
run cleanup 2 bash -c "sleep 30 & echo \$! > '$work/cleanup.child'; echo work; wait"
check "it fails with timeout's status" "$(is "$(cat "$work/cleanup.status")" 124)"
check "it names the deadline it hit" "$(contains "$(cat "$work/cleanup.err")" "$deadline_line")"
check "the work ran before the hang" "$(is "$(cat "$work/cleanup.out")" work)"
check "it stopped at the deadline, not after the hang" "$( [ "$(cat "$work/cleanup.took")" -lt 10 ] && echo true || echo false)"
check "the process the command started stopped with it" "$(gone "$(cat "$work/cleanup.child")")"

echo "clean pass"
run pass 30 bash -c 'echo "work under $TEST_TIMEOUT s"'
check "it passes" "$(is "$(cat "$work/pass.status")" 0)"
check "the command's output is kept, with the budget, the deadline of 30 s less 5 s, as TEST_TIMEOUT" "$(is "$(cat "$work/pass.out")" "work under 25 s")"
check "the deadline prints nothing" "$(is "$(cat "$work/pass.err")" "")"
run short 2 bash -c 'echo "work under $TEST_TIMEOUT s"'
check "a deadline of 5 s or less gives a budget of 1 s, never 0" "$(is "$(cat "$work/short.out")" "work under 1 s")"
before=$(date +%s)
run end 30 bash -c 'echo "$LEGION_DEADLINE_END"'
after=$(date +%s)
end=$(cat "$work/end.out")
check "the command reads the budget's end, its start plus 25 s in epoch seconds, as LEGION_DEADLINE_END (read $end)" \
  "$( [ "$end" -ge $((before + 25)) ] && [ "$end" -le $((after + 25)) ] && echo true || echo false)"

echo "own failure"
run own 2 bash -c 'exit 3'
check "the command's status is kept" "$(is "$(cat "$work/own.status")" 3)"
check "no deadline line" "$(is "$(cat "$work/own.err")" "")"

echo "outside TERM"
"$deadline" 30 bash -c "sleep 30 & echo \$! > '$work/outside.child'; wait" > "$work/outside.out" 2> "$work/outside.err" &
outer=$!
for _ in $(seq 50); do
  [ ! -s "$work/outside.child" ] || break
  sleep 0.1
done
start=$SECONDS
kill -TERM "$outer"
status=0
wait "$outer" || status=$?
check "the command started" "$( [ -s "$work/outside.child" ] && echo true || echo false)"
check "deadline.sh fails" "$( [ "$status" -ne 0 ] && echo true || echo false)"
check "it stopped at once, not at its deadline" "$( [ $((SECONDS - start)) -lt 10 ] && echo true || echo false)"
check "no deadline line" "$(is "$(cat "$work/outside.err")" "")"
check "the process the command started stopped" "$(gone "$(cat "$work/outside.child")")"

echo "usage"
run words 2s true
check "a deadline with a unit is refused" "$(is "$(cat "$work/words.status")" 2)"
check "the refusal names the deadline" "$(contains "$(cat "$work/words.err")" "the deadline '2s' is not a whole number")"
run zero 0 true
check "a deadline of 0 is refused" "$(is "$(cat "$work/zero.status")" 2)"
run nothing 2
check "a deadline with no command is refused" "$(is "$(cat "$work/nothing.status")" 2)"

summary "deadline.sh stops a hang in setup or cleanup at its deadline and names it, and keeps a run that ends inside it"
