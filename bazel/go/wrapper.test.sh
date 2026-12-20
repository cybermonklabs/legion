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
#   TERM at the deadline
#                   a checked inner still running at the deadline ignores TERM, as a rules_go test
#                   does, and what it writes after the TERM, Go's goroutine dump at its own alarm,
#                   still reaches the test's output and inner.log, while the process it started
#                   stops at the TERM;
#   time spent before the inner
#                   under deadline.sh, the inner reads as TEST_TIMEOUT the whole seconds left of
#                   the deadline's budget (5 s short of its TERM) less one, after what a runner
#                   spent first (the builds dispatch-build-test.sh prepares), so its Go alarm
#                   comes before the TERM;
#                   with no deadline the TEST_TIMEOUT it was given is kept, and a deadline already
#                   past gives 1 s, never 0, which would turn Go's alarm off;
#   plain           with no option the inner runs with its arguments alone;
#   shard           with --shard 1 3 the inner runs as shard 1 of 3 (TEST_TOTAL_SHARDS,
#                   TEST_SHARD_INDEX and a TEST_SHARD_STATUS_FILE it can write), after the
#                   inner's own -test.list named this shard's tests and every test it declares
#                   into shard-tests.txt and declared-tests.txt, whose paths the check reads;
#   shard refusals  an index past the count, a count of 1, a target Bazel shards too and a
#                   listing that fails are refused, and the inner never runs;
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

# The stand-in inner test: each argument on a line of its own on stdout, the TEST_TIMEOUT it read,
# one line on stderr, then the status $INNER_STATUS (0 by default).
cat > "$work/inner" <<'SH'
#!/usr/bin/env bash
printf 'arg: %s\n' "$@"
echo "timeout: ${TEST_TIMEOUT:-unset}"
echo "inner stderr" >&2
exit "${INNER_STATUS:-0}"
SH
# The stand-in of an inner still running at a deadline of 2 s: it starts a process of its own, its
# pid in $work/late.child, then ignores TERM, as rules_go's test main does when TEST_TIMEOUT is
# set, and writes its last line, as Go's alarm writes its goroutine dump, 2 s after the TERM.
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
printf '%s\n' "\${GO_TEST_SHARD_TESTS:-unset}" "\${GO_TEST_DECLARED_TESTS:-unset}" > '$work/check.env'
exit "\${CHECK_STATUS:-0}"
SH
# The stand-in of a rules_go test binary's sharding: its five tests, of which -test.list names
# those whose position modulo TEST_TOTAL_SHARDS is TEST_SHARD_INDEX (all where the count is 1 or
# less), as testsInShard deals them, and with LIST_FAILS fails; a run prints the shard it read and
# whether the status file can be written, then its arguments.
cat > "$work/sharded-inner" <<'SH'
#!/usr/bin/env bash
tests=(TestA TestB TestC TestD TestE)
total=${TEST_TOTAL_SHARDS:-0}
if [ "${1:-}" = -test.list ]; then
  [ -z "${LIST_FAILS:-}" ] || exit 1
  for i in "${!tests[@]}"; do
    if [ "$total" -le 1 ] || [ $((i % total)) -eq "$TEST_SHARD_INDEX" ]; then echo "${tests[$i]}"; fi
  done
  exit 0
fi
touch "$TEST_SHARD_STATUS_FILE" && writable=yes || writable=no
echo "shard: ${TEST_SHARD_INDEX:-unset} of ${TEST_TOTAL_SHARDS:-unset}, status file writable: $writable"
printf 'arg: %s\n' "$@"
SH
chmod +x "$work/inner" "$work/late-inner" "$work/tagged-tests" "$work/check" "$work/sharded-inner"

# run <name> <command>...: runs the command with the undeclared outputs at $work/<name>.outputs,
# its stdout in $work/<name>.out, its stderr in $work/<name>.err and its status in
# $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  rm -f "$work/check.args" "$work/check.log" "$work/check.env" "$work/tagged.args"
  mkdir -p "$work/$name.outputs"
  TEST_TMPDIR=$work/$name.tmp TEST_UNDECLARED_OUTPUTS_DIR=$work/$name.outputs "$@" > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}
lines() { paste -sd ' ' - < "$1"; }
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
# A runner that spends 3 s of a deadline of 30 s, whose budget is 25 s, before it runs wrapper.sh,
# as dispatch-build-test.sh prepares its builds: 25 s less 3 s, less the rounding and one second.
run spent "$deadline" 30 bash -c 'sleep 3; exec "$@"' runner "$wrapper" "$work/inner"
left=$(timeout_of spent)
check "it passes" "$(is "$(cat "$work/spent.status")" 0)"
check "the inner reads the seconds left of the budget as TEST_TIMEOUT, 19 to 21 (read $left)" \
  "$( [ "$left" -ge 19 ] && [ "$left" -le 21 ] && echo true || echo false)"
run no_deadline env -u LEGION_DEADLINE_END TEST_TIMEOUT=300 "$wrapper" "$work/inner"
check "with no deadline, the inner reads the TEST_TIMEOUT it was given" "$(is "$(timeout_of no_deadline)" 300)"
run past env LEGION_DEADLINE_END=$(($(date +%s) - 5)) TEST_TIMEOUT=30 "$wrapper" "$work/inner"
check "with the deadline already past, the inner reads 1 s, never 0" "$(is "$(timeout_of past)" 1)"

echo "plain"
run plain "$wrapper" "$work/inner" -test.v
check "it passes" "$(is "$(cat "$work/plain.status")" 0)"
check "the inner runs with its arguments alone" "$(is "$(grep '^arg: ' "$work/plain.out" | paste -sd ' ' -)" 'arg: -test.v')"

echo "shard"
mkdir -p "$work/shard.tmp"
run shard env TEST_TOTAL_SHARDS=0 TEST_SHARD_INDEX=0 "$wrapper" --shard 1 3 --check "$work/check" "$work/sharded-inner" -test.v
check "it passes" "$(is "$(cat "$work/shard.status")" 0)"
check "the inner runs as shard 1 of 3, and can write the status file rules_go touches" \
  "$(contains "$(cat "$work/shard.out")" '^shard: 1 of 3, status file writable: yes$')"
check "the inner runs with its arguments" "$(is "$(grep '^arg: ' "$work/shard.out" | paste -sd ' ' -)" 'arg: -test.v')"
check "shard-tests.txt holds the tests the inner's -test.list names for shard 1 of 3" \
  "$(is "$(lines "$work/shard.outputs/shard-tests.txt")" 'TestB TestE')"
check "declared-tests.txt holds every test it declares" \
  "$(is "$(lines "$work/shard.outputs/declared-tests.txt")" 'TestA TestB TestC TestD TestE')"
check "the check reads both lists' paths" \
  "$(is "$(lines "$work/check.env")" "$work/shard.outputs/shard-tests.txt $work/shard.outputs/declared-tests.txt")"
check "it says how many of the tests the shard runs" "$(contains "$(cat "$work/shard.err")" 'shard 1 of 3: 2 of the 5 tests')"

echo "shard refusals"
run past_count "$wrapper" --shard 3 3 "$work/sharded-inner"
check "an index past the count is refused" "$(is "$(cat "$work/past_count.status")" 2)"
check "  and the inner never ran" "$(is "$(cat "$work/past_count.out")" "")"
run one_shard "$wrapper" --shard 0 1 "$work/sharded-inner"
check "a count of 1 is refused" "$(is "$(cat "$work/one_shard.status")" 2)"
run bazel_shards env TEST_TOTAL_SHARDS=2 TEST_SHARD_INDEX=0 "$wrapper" --shard 0 2 "$work/sharded-inner"
check "a target Bazel shards too is refused" "$(is "$(cat "$work/bazel_shards.status")" 2)"
check "  naming both" "$(contains "$(cat "$work/bazel_shards.err")" 'give it shards or shard_count, not both')"
check "  and the inner never ran" "$(is "$(cat "$work/bazel_shards.out")" "")"
mkdir -p "$work/list_fails.tmp"
LIST_FAILS=1 run list_fails "$wrapper" --shard 0 2 "$work/sharded-inner"
check "a listing that fails fails the test" "$(is "$(cat "$work/list_fails.status")" 1)"
check "  and the inner never ran" "$(is "$(cat "$work/list_fails.out")" "")"

echo "usage"
run usage "$wrapper" --check "$work/check"
check "no inner is refused" "$(is "$(cat "$work/usage.status")" 2)"

summary "wrapper.sh names a tag's tests before the inner runs, runs an inner as one shard of its tests, runs a check over the output of an inner that passed, keeps what an inner writes after a deadline's TERM, and gives the inner the seconds left of its deadline"
