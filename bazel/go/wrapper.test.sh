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

cat >"$work/select-inner" <<'SH'
#!/usr/bin/env bash
# Reads its selection as rules_go's test main does: Bazel's --test_filter, then the flags up to --,
# each of which replaces the last. A benchmark is listed, and -test.run never runs one.
tests=(TestMine TestOther TestThird)
if [[ ${1:-} == -test.list ]]; then
  for name in "${tests[@]}" BenchmarkMine; do
    [[ ! $name =~ $2 ]] || printf '%s\n' "$name"
  done
  exit 0
fi
run='' skip=''
IFS=, read -ra filters <<<"${TESTBRIDGE_TEST_ONLY:-}"
for filter in "${filters[@]}"; do
  if [[ $filter == -* ]]; then skip=${skip:+$skip|}${filter#-}; else run=${run:+$run|}$filter; fi
done
while (($#)); do
  case $1 in
    --) break ;;
    -test.run) run=$2 && shift ;;
    -test.run=*) run=${1#*=} ;;
    -test.skip) skip=$2 && shift ;;
    -test.skip=*) skip=${1#*=} ;;
  esac
  shift
done
ran=()
for name in "${tests[@]}"; do
  [[ -z $run || $name =~ ${run%%/*} ]] || continue
  [[ -z $skip || ! $name =~ $skip ]] || continue
  ran+=("$name")
done
printf 'ran=%s\nskip=%s\n' "${ran[*]}" "$skip"
{
  for name in "${ran[@]}"; do printf '{"case":"%s","status":"pass","seconds":0}\n' "$name"; done
  printf '{"complete":true}\n'
} >"$LEGION_GO_CASE_RECORD"
SH
cat >"$work/tagged-tests" <<'SH'
#!/bin/sh
printf '%s\n' '^(TestMine)$'
SH
chmod +x "$work/select-inner" "$work/tagged-tests"
select_wrapper() {
  local outputs run_env=()
  outputs=$(mktemp -d "$work/select.XXXXXX")
  mkdir "$outputs/casecap"
  [[ -z ${select_filter:-} ]] || run_env+=(TESTBRIDGE_TEST_ONLY="$select_filter")
  env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX -u TESTBRIDGE_TEST_ONLY TEST_UNDECLARED_OUTPUTS_DIR="$outputs" \
    TEST_TMPDIR="$work" LEGION_GO_TARGET_ARG_COUNT="$1" "${run_env[@]}" "$wrapper" "${@:2}"
}
select_runs() {
  local want=$1 got
  shift
  got=$(select_wrapper "$@" 2>"$work/select.err") ||
    { echo "a run that had to print '$want' failed:" >&2; cat "$work/select.err" >&2; exit 1; }
  if [[ $got != "$want" ]]; then
    printf 'the inner printed:\n%s\nwant:\n%s\n' "$got" "$want" >&2
    cat "$work/select.err" >&2
    exit 1
  fi
}
own=("$work/select-inner" -test.paniconexit0 -test.run '^(TestMine)$')
select_runs $'ran=TestMine\nskip=^(TestOther)$' 3 "${own[@]}" -test.run '^(TestMine|TestOther)$'
grep -qxF "wrapper.sh: //fixture:go_test: of the tests that -test.run ^(TestMine|TestOther)\$ selects, the target's own -test.run ^(TestMine)\$ leaves out 1, which -test.skip leaves out too" "$work/select.err"
select_runs '' 3 "${own[@]}" '-test.run=^TestOther$'
grep -qxF "wrapper.sh: //fixture:go_test: the target's own selection holds none of the tests that -test.run ^TestOther\$ selects, so no test ran" "$work/select.err"
if select_wrapper 3 "${own[@]}" -test.run '^TestNothing$' >"$work/select.out" 2>"$work/select.err"; then
  echo 'a caller -test.run that selects no test of the binary passed' >&2
  exit 1
fi
grep -qxF 'wrapper.sh: //fixture:go_test: no tests matched filter ^TestNothing$' "$work/select.err"
select_runs $'ran=TestMine\nskip=^(TestOther)$' 3 "${own[@]}" -test.run '^(TestMine|TestOther)$/sub'
select_runs $'ran=TestMine\nskip=^(TestOther)$' 3 "${own[@]}" -test.run '^(TestMine|TestOther)$' -- -test.skip '^(TestMine)$'
select_runs $'ran=TestMine\nskip=^(TestOther)$' 1 --tagged "$work/tagged-tests" fixture . "$work/select-inner" -test.paniconexit0 -test.run '^(TestMine|TestOther)$'
both=("$work/select-inner" -test.paniconexit0 -test.run '^(TestMine|TestOther)$')
select_runs $'ran=TestMine\nskip=^(TestThird|TestOther)$' 3 "${both[@]}" -test.run Test -test.skip '^(TestOther)$'
select_filter='-^TestOther$' select_runs $'ran=TestMine\nskip=^(TestThird|TestOther)$' 3 "${both[@]}" -test.run Test
skips=("$work/select-inner" -test.paniconexit0 -test.skip '^(TestThird)$')
select_runs $'ran=TestMine\nskip=^(TestThird|TestOther)$' 3 "${skips[@]}" -test.skip '^(TestOther)$'
select_runs '' 3 "${skips[@]}" -test.run '^(TestThird)$'
select_runs $'ran=TestOther\nskip=' 1 "$work/select-inner" -test.paniconexit0 -test.run '^TestOther$'
select_filter='^TestMine$' select_runs $'ran=TestMine\nskip=' 3 "${both[@]}"
select_filter='^(TestMine|TestOther)$' select_runs $'ran=TestMine\nskip=^(TestOther)$' 3 "${own[@]}"
select_filter='^TestOther$' select_runs '' 3 "${own[@]}"
grep -qxF "wrapper.sh: //fixture:go_test: the target's own selection holds none of the tests that --test_filter ^TestOther\$ selects, so no test ran" "$work/select.err"
select_filter='-^TestOther$' select_runs $'ran=TestMine\nskip=^(TestThird|TestOther)$' 3 "${skips[@]}"
if select_filter='^TestNothing$' select_wrapper 3 "${own[@]}" >"$work/select.out" 2>"$work/select.err"; then
  echo 'a --test_filter that selects no test of the binary passed' >&2
  exit 1
fi
grep -qxF 'wrapper.sh: //fixture:go_test: no tests matched filter ^TestNothing$' "$work/select.err"
