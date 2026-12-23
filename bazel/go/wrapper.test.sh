#!/usr/bin/env bash
# Under deadline.sh, the Go wrapper keeps a checked inner's output after TERM and gives the inner
# the seconds left in the budget (5 s before TERM), less one. An expired budget gives 1 s, never 0.
# At the deadline a checked inner can ignore TERM and write a goroutine dump before it exits;
# the dump must still reach the test output and inner.log, while the inner's child stops.
#   shard           with --shard 1 3 the inner runs as shard 1 of 3 (TEST_TOTAL_SHARDS,
#                   TEST_SHARD_INDEX and a TEST_SHARD_STATUS_FILE it can write), after the
#                   inner's own -test.list named this shard's tests and every test it declares
#                   into shard-tests.txt and declared-tests.txt, whose paths the check reads;
#   shard refusals  an index past the count, a count of 1, a target Bazel shards too and a
#                   listing that fails are refused, and the inner never runs;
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
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
# A checked inner may print its failure in response to TERM, before exiting.
cat > "$work/late-inner" <<SH
#!/usr/bin/env bash
sleep 30 > /dev/null 2>&1 &
echo \$! > '$work/late.child'
trap 'echo "goroutine 1 [running]: the inner stopped on TERM"; exit 2' TERM
echo "inner started"
wait "\$!"
SH
cat > "$work/check" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$@" > '$work/check.args'
printf '%s\n' "\${GO_TEST_SHARD_TESTS:-unset}" "\${GO_TEST_DECLARED_TESTS:-unset}" > '$work/check.env'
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
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/inner" "$work/late-inner" "$work/check" "$work/sharded-inner"

# run <name> <command>...: runs the command with the undeclared outputs at $work/<name>.outputs,
# its stdout in $work/<name>.out, its stderr in $work/<name>.err and its status in
# $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  rm -f "$work/check.args" "$work/check.env"
  mkdir -p "$work/$name.outputs/casecap" "$work/$name.tmp"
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

# The cap checker status must reach the public caller even when the inner exits zero.
# These runner-only controls use no sleeps; the live-clock tests use real Go test binaries.
cat > "$work/cap-inner" <<'SH'
#!/usr/bin/env bash
if [ -n "${LEGION_GO_CASE_RECORD:-}" ] && [ "${NO_CASE_RECORD:-0}" != 1 ]; then
  printf '{"case":"TestCapped","status":"pass","seconds":0.01}\n{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
fi
exit "${CHILD_STATUS:-0}"
SH
cat > "$work/cap-check" <<'SH'
#!/usr/bin/env bash
[ "$#" -eq 8 ] && [ "$1 $2 $3 $4 $5 $6 $7" = "--runner go --target //fixture:go_test --caps default --records" ] || exit 2
[ -s "$8" ] || exit 2
exit "${CAP_CHECK_STATUS:-0}"
SH
chmod +x "$work/cap-inner" "$work/cap-check"
export TEST_SRCDIR="$work" LEGION_CASE_CAPS=default LEGION_CASE_CAP_TARGET=//fixture:go_test LEGION_CASE_CAP_CHECK=cap-check
CAP_CHECK_STATUS=1 run slow "$wrapper" "$work/cap-inner"
check "the cap checker fails the wrapper despite a passing inner" "$(is "$(cat "$work/slow.status")" 1)"
run capped "$wrapper" "$work/cap-inner"
check "a passing cap check keeps a passing action" "$(is "$(cat "$work/capped.status")" 0)"
NO_CASE_RECORD=1 run missing "$wrapper" "$work/cap-inner"
check "a successful inner without records fails instrumentation" "$(is "$(cat "$work/missing.status")" 2)"
CHILD_STATUS=7 CAP_CHECK_STATUS=1 run failed "$wrapper" "$work/cap-inner"
check "a nonzero child status is preserved" "$(is "$(cat "$work/failed.status")" 7)"

echo "TERM at the deadline"
run late "$deadline" 2 "$wrapper" --check "$work/check" "$work/late-inner"
check "it fails with timeout's status" "$(is "$(cat "$work/late.status")" 124)"
check "it names the deadline" "$(contains "$(cat "$work/late.err")" "ran past its deadline of 2 s")"
check "inner.log holds what the inner wrote before the TERM" "$(contains "$(cat "$work/late.outputs/inner.log")" '^inner started$')"
check "inner.log holds what the inner wrote after the TERM" "$(contains "$(cat "$work/late.outputs/inner.log")" '^goroutine 1 \[running\]')"
check "so does the test's output" "$(contains "$(cat "$work/late.out")" '^goroutine 1 \[running\]')"
check "the process the inner started stopped at the TERM" "$(gone "$(cat "$work/late.child")")"
check "the check never ran" "$( [ ! -e "$work/check.args" ] && echo true || echo false)"

echo "time spent before the inner"
# Simulate a runner spending three seconds of the 25-second budget without waiting.
epoch=$(date +%s)
mkdir "$work/clock"
cat > "$work/clock/date" <<'SH'
#!/usr/bin/env bash
[ "$#" = 1 ] && [ "$1" = +%s ] || exit 2
printf '%s\n' "$WRAPPER_TEST_EPOCH"
SH
chmod +x "$work/clock/date"
run spent env PATH="$work/clock:$PATH" WRAPPER_TEST_EPOCH=$((epoch + 3)) \
  LEGION_DEADLINE_END=$((epoch + 25)) TEST_TIMEOUT=25 "$wrapper" "$work/inner"
check "it passes" "$(is "$(cat "$work/spent.status")" 0)"
check "the inner reads the remaining 22 seconds less one" "$(is "$(timeout_of spent)" 21)"
run no_deadline env -u LEGION_DEADLINE_END TEST_TIMEOUT=300 "$wrapper" "$work/inner"
check "with no deadline, the inner reads the TEST_TIMEOUT it was given" "$(is "$(timeout_of no_deadline)" 300)"
run past env PATH="$work/clock:$PATH" WRAPPER_TEST_EPOCH="$epoch" \
  LEGION_DEADLINE_END=$((epoch - 5)) TEST_TIMEOUT=30 "$wrapper" "$work/inner"
check "with the deadline already past, the inner reads 1 s, never 0" "$(is "$(timeout_of past)" 1)"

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

summary "wrapper.sh keeps output after TERM, gives the inner the seconds left of its deadline, and runs one shard of its tests"
