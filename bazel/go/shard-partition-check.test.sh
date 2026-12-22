#!/usr/bin/env bash
# Harness for bazel/go/shard-partition-check.sh, over a stand-in test binary that lists its seven
# tests as rules_go's test main deals them (position modulo TEST_TOTAL_SHARDS is TEST_SHARD_INDEX),
# and BenchmarkListing in every shard, as rules_go deals no benchmark, each name only where it
# matches the -test.list pattern, as Go lists them, unless FAKE_MODE plants a fault:
#   good     the deal holds: it passes, printing each shard's count and the total of the tests
#            alone, since the check lists no benchmark (CI's first run of the API's binary listed
#            its fifteen benchmarks in all eight shards before it did);
#   drop     shard 1 leaves TestE out (the control the deal's test must fail on): it fails, naming it;
#   example  an example lists in every shard, as rules_go deals no example: it fails, naming it;
#   fuzz     a fuzz target lists in every shard, and its seed corpus runs in each: it fails;
#   ignore   every shard lists every test (a binary that reads no shard): it fails;
#   unknown  a shard lists a name the binary does not declare: it fails, naming it;
#   empty    the binary lists nothing: it fails as UNKNOWN, never as a pass;
#   bad-exit the first shard prints its correct list but exits unsuccessfully: it must fail;
# and a count of shards below 2 is refused.
#
# Run from anywhere: bash bazel/go/shard-partition-check.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script=$script_dir/shard-partition-check.sh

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

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

cat > "$work/binary" <<'SH'
#!/usr/bin/env bash
[ "$1" = -test.list ] || exit 3
pattern=${2:?-test.list takes a pattern}
mode=${FAKE_MODE:-good}
[ "$mode" != empty ] || exit 0
tests=(TestA TestB TestC TestD TestE TestF TestG)
total=${TEST_TOTAL_SHARDS:-0}
if [ "$total" -gt 1 ] && [ -n "${TEST_SHARD_STATUS_FILE:-}" ]; then : > "$TEST_SHARD_STATUS_FILE"; fi
names=()
for i in "${!tests[@]}"; do
  if [ "$total" -le 1 ] || [ "$mode" = ignore ] || [ $((i % total)) -eq "$TEST_SHARD_INDEX" ]; then
    if [ "$mode" = drop ] && [ "$total" -gt 1 ] && [ "${tests[$i]}" = TestE ]; then continue; fi
    names+=("${tests[$i]}")
  fi
done
names+=(BenchmarkListing)
if [ "$mode" = example ]; then names+=(ExampleListing); fi
if [ "$mode" = fuzz ]; then names+=(FuzzListing); fi
if [ "$mode" = unknown ] && [ "${TEST_SHARD_INDEX:-}" = 0 ] && [ "$total" -gt 1 ]; then names+=(TestGhost); fi
for name in "${names[@]}"; do
  if [[ $name =~ $pattern ]]; then echo "$name"; fi
done
if [ "$mode" = bad-exit ] && [ "$total" -gt 1 ] && [ "$TEST_SHARD_INDEX" -eq 0 ]; then exit 12; fi
exit 0
SH
chmod +x "$work/binary"

# run <name> <mode> <shards>: the check over the stand-in, its output in $work/<name>.out and its
# status in $work/<name>.status.
run() {
  local status=0
  FAKE_MODE=$2 TEST_TMPDIR=$work "$check_script" "$work/binary" "$3" > "$work/$1.out" 2>&1 || status=$?
  echo "$status" > "$work/$1.status"
}
out() { cat "$work/$1.out"; }
status() { cat "$work/$1.status"; }

echo "good"
run good good 3
check "it passes" "$(is "$(status good)" 0)"
check "it prints each shard's count" "$(contains "$(out good)" 'shard 1 of 3 (TEST_SHARD_INDEX=0): 3 tests')"
check "  and the total" "$(contains "$(out good)" 'total: 7 tests declared, 7 listed over 3 shards')"

echo "drop"
run drop drop 3
check "it fails" "$(is "$(status drop)" 1)"
check "it names the test no shard runs" "$(contains "$(out drop)" 'no shard runs these declared tests: TestE')"

echo "fuzz"
run fuzz fuzz 3
check "it fails" "$(is "$(status fuzz)" 1)"
check "it names the fuzz target every shard lists" "$(contains "$(out fuzz)" 'run in more than one shard (or twice in one): FuzzListing')"

echo "example"
run example example 3
check "it fails" "$(is "$(status example)" 1)"
check "it names the example every shard lists" "$(contains "$(out example)" 'run in more than one shard (or twice in one): ExampleListing')"

echo "ignore"
run ignore ignore 3
check "it fails" "$(is "$(status ignore)" 1)"
check "it says the binary reads no shard" "$(contains "$(out ignore)" 'lists all 7 tests: the binary does not read its shard')"

echo "unknown"
run unknown unknown 3
check "it fails" "$(is "$(status unknown)" 1)"
check "it names the undeclared test" "$(contains "$(out unknown)" 'does not declare: TestGhost')"

echo "empty"
run empty empty 3
check "it fails" "$(is "$(status empty)" 1)"
check "  as UNKNOWN" "$(contains "$(out empty)" 'UNKNOWN')"

echo "bad exit with a complete listing"
run bad-exit bad-exit 3
check "it fails" "$(is "$(status bad-exit)" 1)"
check "it reports the first child's exit" "$(contains "$(out bad-exit)" 'shard 1 exited 12 while listing tests')"

echo "count"
run one good 1
check "a count of 1 is refused" "$(is "$(status one)" 2)"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ] || exit 1
echo "PASS: shard-partition-check.sh passes a deal of each test to one shard and fails on a dropped, doubled or undeclared test, a binary that ignores its shard and an empty listing"
