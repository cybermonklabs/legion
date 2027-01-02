#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/wrapper.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/wrapper.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir "$work/clock" "$work/outputs"
mkfifo "$work/ready"
exec 3<>"$work/ready"
export WRAPPER_TEST_WORK=$work
cat > "$work/inner" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$TEST_TIMEOUT"
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
cat > "$work/cap-check" <<'SH'
#!/usr/bin/env bash
[ -s "${@: -1}" ]
SH
chmod +x "$work/cap-check"
export TEST_SRCDIR="$work" LEGION_CASE_CAPS=default LEGION_CASE_CAP_TARGET=//fixture:go_test LEGION_CASE_CAP_CHECK=cap-check TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs"
mkdir -p "$work/outputs/casecap"
cat > "$work/clock/date" <<'SH'
#!/usr/bin/env bash
[ "$#" = 1 ] && [ "$1" = +%s ] || exit 2
printf '%s\n' 1003
SH
cat > "$work/check" <<'SH'
#!/usr/bin/env bash
touch "$WRAPPER_TEST_WORK/check-ran"
exit "${WRAPPER_CHECK_STATUS:-0}"
SH
cat > "$work/late-inner" <<'SH'
#!/usr/bin/env bash
bash -c '
sleep infinity &
trap '\''printf "child-term\\n" > "$WRAPPER_TEST_WORK/child"; exit 0'\'' TERM
printf "ready\n" >&3
wait "$!"
' &
child=$!
trap 'printf "%s\n" after-term; wait "$child"; exit 3' TERM
printf '%s\n' before-term
printf 'ready\n' >&3
wait "$child"
SH
chmod +x "$work/inner" "$work/clock/date" "$work/check" "$work/late-inner"

assert_timeout() {
  local want=$1 got outputs="$work/timeout-$1"
  shift
  mkdir -p "$outputs/casecap"
  got=$(env TEST_UNDECLARED_OUTPUTS_DIR="$outputs" PATH="$work/clock:$PATH" TEST_TIMEOUT=300 "$@" "$wrapper" "$work/inner")
  if [ "$got" != "$want" ]; then
    printf 'inner received timeout %s, want %s\n' "$got" "$want" >&2
    exit 1
  fi
}
assert_timeout 21 LEGION_DEADLINE_END=1025
assert_timeout 1 LEGION_DEADLINE_END=995
assert_timeout 300 LEGION_DEADLINE_END=
diff -r "$work/timeout-21/casecap" "$work/timeout-1/casecap"

cat > "$work/race-env" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "${GORACE:-}"
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/race-env"
mkdir -p "$work/race-unset/casecap" "$work/race-kept/casecap" "$work/race-added/casecap"
if [[ $(env -u GORACE TEST_UNDECLARED_OUTPUTS_DIR="$work/race-unset" "$wrapper" "$work/race-env") != atexit_sleep_ms=0 ]]; then
  echo 'inner inherited the race runtime exit delay instead of the wrapper default' >&2
  exit 1
fi
[[ $(GORACE='halt_on_error=1 atexit_sleep_ms=40' TEST_UNDECLARED_OUTPUTS_DIR="$work/race-kept" "$wrapper" "$work/race-env") == 'halt_on_error=1 atexit_sleep_ms=40' ]]
[[ $(GORACE=halt_on_error=1 TEST_UNDECLARED_OUTPUTS_DIR="$work/race-added" "$wrapper" "$work/race-env") == 'halt_on_error=1 atexit_sleep_ms=0' ]]

TEST_UNDECLARED_OUTPUTS_DIR=$work/outputs setsid "$wrapper" --check "$work/check" "$work/late-inner" > "$work/out" &
outer=$!
if ! read -r -t 5 -u 3 || ! read -r -t 5 -u 3; then
  kill -KILL -- "-$outer" "$outer" 2>/dev/null || true
  wait "$outer" || true
  echo 'inner and its child did not both become ready' >&2
  exit 1
fi
kill -TERM -- "-$outer"
status=0
wait "$outer" || status=$?
[ "$status" = 3 ]
printf '%s\n' before-term after-term > "$work/expected"
cmp "$work/expected" "$work/out"
cmp "$work/expected" "$work/outputs/inner.log"
[ "$(cat "$work/child")" = child-term ]
[ ! -e "$work/check-ran" ]

for want in 0 7; do
  rm -f "$work/check-ran"
  outputs=$work/check-$want
  mkdir -p "$outputs/casecap"
  status=0
  TEST_TIMEOUT=30 WRAPPER_CHECK_STATUS=$want TEST_UNDECLARED_OUTPUTS_DIR="$outputs" \
    "$wrapper" --check "$work/check" "$work/inner" || status=$?
  [ -f "$work/check-ran" ]
  [ "$status" = "$want" ]
done

cat > "$work/native" <<'SH'
#!/bin/sh
exec "$@"
SH
chmod +x "$work/native"
mkdir -p "$work/native-outputs/casecap"
for _ in 1 2; do
  TEST_TIMEOUT=30 TEST_UNDECLARED_OUTPUTS_DIR="$work/native-outputs" \
    "$wrapper" --native native "$work/inner" >/dev/null
done
records=("$work/native-outputs"/casecap/go-*.jsonl)
[[ ${#records[@]} == 2 && -s ${records[0]} && -s ${records[1]} ]]

cat >"$work/filter-inner" <<'SH'
#!/bin/sh
if [ "${1:-}" = -test.list ]; then
  printf '%s\n' TestFirst
  exit 0
fi
printf 'shards=%s\n' "${TEST_TOTAL_SHARDS:-0}"
filter=${TESTBRIDGE_TEST_ONLY:-} skip=''
case $filter in
  -*) skip=${filter#-} filter='' ;;
esac
while [ "$#" -gt 0 ]; do
  case $1 in
    -test.run) shift; filter=$1 ;;
    -test.run=*) filter=${1#*=} ;;
    -test.skip) shift; skip=$1 ;;
    -test.skip=*) skip=${1#*=} ;;
  esac
  shift
done
case $filter in
  '^TestFirst$') selected=1 ;;
  '') selected=${FILTER_INNER_ALL:-0} ;;
  *) selected=0 ;;
esac
[ "$skip" != '^TestFirst$' ] || selected=0
if [ "$selected" = 1 ]; then
  printf '{"case":"TestFirst","status":"pass","seconds":0}\n'
fi >"$LEGION_GO_CASE_RECORD"
printf '{"complete":true}\n' >>"$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/filter-inner"
filter_wrapper() {
  local outputs
  outputs=$(mktemp -d "$work/filter.XXXXXX")
  mkdir "$outputs/casecap"
  env TEST_UNDECLARED_OUTPUTS_DIR="$outputs" TEST_TOTAL_SHARDS=0 TEST_TMPDIR="$work" \
    LEGION_GO_TARGET_ARG_COUNT=1 TESTBRIDGE_TEST_ONLY="$1" \
    "$wrapper" --shard 1 3 "$work/filter-inner" -test.run='^TestFirst$' "${@:2}"
}
[[ $(filter_wrapper '') == shards=3 ]] || { echo 'declared Go args must not bypass sharding' >&2; exit 1; }
[[ $(filter_wrapper '-^TestOmitted$,-^TestAlsoOmitted$') == shards=3 ]] || { echo 'Bazel exclusions must not bypass sharding' >&2; exit 1; }
[[ $(filter_wrapper '^TestFirst$') == shards=0 ]] || { echo 'Bazel filter did not bypass sharding' >&2; exit 1; }
[[ $(filter_wrapper '-^TestOmitted$,^TestFirst$') == shards=0 ]] || { echo 'Bazel inclusion after an exclusion did not bypass sharding' >&2; exit 1; }
[[ $(filter_wrapper '' -test.count=2 -test.run '^TestFirst$') == shards=0 ]] || { echo 'caller Go filter did not bypass sharding' >&2; exit 1; }
if filter_wrapper '' '-test.run=^TestDoesNotExist$' >"$work/filter.out" 2>"$work/filter.err"; then
  echo 'an empty filtered selection passed' >&2
  exit 1
fi
grep -qxF 'wrapper.sh: //fixture:go_test: no tests matched filter ^TestDoesNotExist$' "$work/filter.err"

unsharded_wrapper() {
  local outputs run_env=()
  outputs=$(mktemp -d "$work/unsharded.XXXXXX")
  mkdir "$outputs/casecap"
  [[ -z ${bazel_shards:-} ]] || run_env+=(TEST_TOTAL_SHARDS="$bazel_shards" TEST_SHARD_INDEX=1)
  [[ -z ${test_filter:-} ]] || run_env+=(TESTBRIDGE_TEST_ONLY="$test_filter")
  [[ -z ${inner_all:-} ]] || run_env+=(FILTER_INNER_ALL=1)
  env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u TESTBRIDGE_TEST_ONLY TEST_UNDECLARED_OUTPUTS_DIR="$outputs" \
    TEST_TMPDIR="$work" "${run_env[@]}" "$wrapper" "$work/filter-inner" "$@"
}
unsharded_fails() {
  local want=$1
  shift
  if unsharded_wrapper "$@" >"$work/unsharded.out" 2>"$work/unsharded.err"; then
    echo "an unsharded run passed that had to fail with: $want" >&2
    exit 1
  fi
  grep -qxF "wrapper.sh: //fixture:go_test: $want" "$work/unsharded.err" ||
    { echo "want '$want' in:" >&2; cat "$work/unsharded.err" >&2; exit 1; }
}
out=$(unsharded_wrapper -test.run '^TestFirst$') || { echo 'an unsharded run whose selector matched a test failed' >&2; exit 1; }
[[ $out == shards=0 ]]
out=$(unsharded_wrapper) || { echo 'an unsharded run that names no tests must keep passing with no case' >&2; exit 1; }
[[ $out == shards=0 ]]
if unsharded_wrapper -test.run '^TestFirst$' '-test.run=^TestDoesNotExist$' >"$work/unsharded.out" 2>"$work/unsharded.err"; then
  echo 'an unsharded run whose selector matched no test passed' >&2
  exit 1
fi
grep -qxF 'wrapper.sh: //fixture:go_test: no tests matched filter ^TestDoesNotExist$' "$work/unsharded.err"
out=$(bazel_shards=3 unsharded_wrapper '-test.run=^TestDoesNotExist$') || { echo 'a shard of shard_count that holds none of the named tests failed' >&2; exit 1; }
[[ $out == shards=3 ]]
out=$(test_filter='^TestFirst$' unsharded_wrapper) || { echo 'an unsharded run whose --test_filter matched a test failed' >&2; exit 1; }
[[ $out == shards=0 ]]
test_filter='^TestDoesNotExist$' unsharded_fails 'no tests matched filter ^TestDoesNotExist$'
out=$(inner_all=1 unsharded_wrapper -test.skip '^TestOther$') || { echo 'an unsharded run whose -test.skip left a test failed' >&2; exit 1; }
[[ $out == shards=0 ]]
inner_all=1 unsharded_fails '-test.skip ^TestFirst$ skipped every test' -test.skip '^TestFirst$'
unsharded_fails 'no tests matched filter ^TestFirst$ and -test.skip ^TestFirst$' -test.run '^TestFirst$' '-test.skip=^TestFirst$'
out=$(bazel_shards=3 test_filter='^TestDoesNotExist$' unsharded_wrapper) || { echo 'a shard of shard_count that holds none of the filtered tests failed' >&2; exit 1; }
[[ $out == shards=3 ]]
out=$(bazel_shards=3 inner_all=1 unsharded_wrapper -test.skip '^TestFirst$') || { echo 'a shard of shard_count whose tests -test.skip skips failed' >&2; exit 1; }
[[ $out == shards=3 ]]
out=$(inner_all=1 test_filter='-^TestOther$' unsharded_wrapper) || { echo 'an unsharded run whose skip-only --test_filter left a test failed' >&2; exit 1; }
[[ $out == shards=0 ]]
inner_all=1 test_filter='-^TestFirst$' unsharded_fails '--test_filter -^TestFirst$ skipped every test'
inner_all=1 test_filter='-^TestFirst$' unsharded_fails '-test.skip ^TestFirst$ skipped every test' -test.skip '^TestFirst$'
inner_all=1 test_filter='-^TestFirst$' unsharded_fails '--test_filter -^TestFirst$ skipped every test' '-test.run='
test_filter='-^TestFirst$' unsharded_fails 'no tests matched filter ^TestFirst$ and --test_filter -^TestFirst$' -test.run '^TestFirst$'
out=$(bazel_shards=3 inner_all=1 test_filter='-^TestFirst$' unsharded_wrapper) || { echo 'a shard of shard_count whose tests a skip-only --test_filter skips failed' >&2; exit 1; }
[[ $out == shards=3 ]]
test_filter=',' unsharded_fails 'no tests matched filter ,'

cat >"$work/stored-inner" <<'SH'
#!/bin/bash
if [ "${1:-}" = -test.list ]; then
  printf '%s\n' TestA TestB TestC
  exit 0
fi
printf '%s\n' "$@" > "$WRAPPER_TEST_WORK/stored-args"
skip='^$'
while [ "$#" -gt 0 ]; do
  case $1 in
    -test.skip) shift; skip=$1 ;;
    -test.skip=*) skip=${1#*=} ;;
  esac
  shift
done
for name in TestA TestB TestC; do
  [[ $name =~ $skip ]] || printf '{"case":"%s","status":"pass","seconds":0}\n' "$name"
done > "$LEGION_GO_CASE_RECORD"
printf '{"complete":true}\n' >> "$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/stored-inner"
mkdir -p "$work/_main/fixture"
stored_list=$work/_main/fixture/go_test_stored_passes.tsv
stored_wrapper() {
  local outputs code=0
  outputs=$(mktemp -d "$work/stored.XXXXXX")
  mkdir "$outputs/casecap"
  stored_outputs=$outputs
  rm -f "$work/stored-args"
  env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u TESTBRIDGE_TEST_ONLY TEST_UNDECLARED_OUTPUTS_DIR="$outputs" TEST_TMPDIR="$work" \
    "$wrapper" "$@" 2>"$work/stored.err" || code=$?
  return "$code"
}
stored_args() { paste -sd ' ' "$work/stored-args"; }

rm -f "$stored_list"
stored_wrapper "$work/stored-inner" -test.v
[[ $(stored_args) == '-test.v' ]] || { echo "without stored passes the inner got $(stored_args)" >&2; exit 1; }
: > "$stored_list"
stored_wrapper "$work/stored-inner" -test.v
[[ $(stored_args) == '-test.v' ]] || { echo "with an empty list the inner got $(stored_args)" >&2; exit 1; }

printf 'TestA\tstored pass recorded at c1\nTestC\n' > "$stored_list"
stored_wrapper "$work/stored-inner" -test.v
[[ $(stored_args) == '-test.skip ^(TestA|TestC)$ -test.v' ]] || { echo "the inner got $(stored_args)" >&2; exit 1; }
grep -qxF 'wrapper.sh: //fixture:go_test: leaves out 2 of its 3 tests, each by a stored pass that still holds' "$work/stored.err"
grep -qxF 'wrapper.sh: left out TestA: stored pass recorded at c1' "$work/stored.err"
grep -qxF 'wrapper.sh: left out TestC: a stored pass holds' "$work/stored.err"
printf 'TestA\tstored pass recorded at c1\nTestC\ta stored pass holds\n' | cmp - "$stored_outputs/left-out-tests.tsv"
[[ $(sed -n 's/.*"case":"\([^"]*\)".*/\1/p' "$stored_outputs/casecap/go-cases.jsonl") == TestB ]]

printf 'TestA\tstored pass recorded at c1\n' > "$stored_list"
stored_wrapper "$work/stored-inner" -test.skip '^(TestB)$' -test.v
[[ $(stored_args) == '-test.skip ^(TestB|TestA)$ -test.v' ]] || { echo "with its own skip the inner got $(stored_args)" >&2; exit 1; }
printf 'TestA\nTestC\n' > "$stored_list"
stored_wrapper "$work/stored-inner" -test.skip '^(TestB)$' -test.v
grep -qxF 'wrapper.sh: //fixture:go_test: every test that would run is left out, so the inner does not start' "$work/stored.err"
[ ! -e "$work/stored-args" ] || { echo 'the inner started with nothing left to run' >&2; exit 1; }

printf 'TestA\nTestZ\tstored pass recorded at c1\n' > "$stored_list"
if stored_wrapper "$work/stored-inner" -test.v; then
  echo 'a list that names no test of the inner passed' >&2
  exit 1
fi
grep -qF 'the stored passes name TestZ, which is no test of' "$work/stored.err"
[ ! -e "$work/stored-args" ] || { echo 'the inner ran its tests with a wrong list' >&2; exit 1; }
[ ! -s "$stored_outputs/left-out-tests.tsv" ] || { echo 'a wrong list still named tests as left out' >&2; exit 1; }
printf 'Test.A\n' > "$stored_list"
if stored_wrapper "$work/stored-inner" -test.v; then
  echo 'a list with a name that is no Go name passed' >&2
  exit 1
fi

printf 'TestA\tstored pass recorded at c1\n' > "$stored_list"
for whole in "-test.run ^TestB\$" "-test.skip ^TestB" "-test.skip ^(TestB)\$ -test.skip ^(TestC)\$"; do
  read -ra whole_args <<< "$whole"
  stored_wrapper "$work/stored-inner" "${whole_args[@]}" || true
  [[ $(stored_args) == "$whole" ]] || { echo "with $whole the inner got $(stored_args)" >&2; exit 1; }
  grep -qF 'wrapper.sh: //fixture:go_test: runs whole in spite of 1 stored passes' "$work/stored.err"
done
stored_outputs=$(mktemp -d "$work/stored.XXXXXX")
mkdir "$stored_outputs/casecap"
TESTBRIDGE_TEST_ONLY='^TestB$' TEST_UNDECLARED_OUTPUTS_DIR="$stored_outputs" TEST_TMPDIR="$work" \
  "$wrapper" "$work/stored-inner" -test.v 2>"$work/stored.err" || true
grep -qF 'runs whole in spite of 1 stored passes: its tests are chosen by name' "$work/stored.err"

printf 'TestA\tstored pass recorded at c1\n' > "$stored_list"
stored_wrapper "$work/stored-inner" -test.v -- -test.skip x
[[ $(stored_args) == '-test.skip ^(TestA)$ -test.v -- -test.skip x' ]] || { echo "after -- the inner got $(stored_args)" >&2; exit 1; }
rm -f "$stored_list"
