#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/wrapper.sh
export LEGION_GO_TESTSELECT="$PWD/${LEGION_GO_TESTSELECT:?Bazel sets the helper runfile}"
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/wrapper.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir "$work/clock" "$work/outputs"
mkfifo "$work/ready"
exec 3<>"$work/ready"
export WRAPPER_TEST_WORK=$work
cat > "$work/inner" <<'SH'
#!/usr/bin/env bash
[[ ${1:-} != -test.list ]] || { echo 'unfiltered target must not need a listing' >&2; exit 7; }
printf '%s\n' "$TEST_TIMEOUT"
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
cat > "$work/cap-check" <<'SH'
#!/usr/bin/env bash
[ -s "${@: -1}" ] || exit 2
exit "${WRAPPER_CAP_STATUS:-0}"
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
[[ ${1:-} != -test.list ]] || exit 0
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
[[ ${1:-} != -test.list ]] || exit 0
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
#!/usr/bin/env bash
if [[ -n ${LEGION_GO_TEST_INVENTORY:-} ]]; then
  printf '%s\n' '{"Tests":["TestFirst"],"Shard":["TestFirst"],"Flags":{}}' >"$LEGION_GO_TEST_INVENTORY/inventory.json"
  exit 0
fi
if [ "${1:-}" = -test.list ]; then
  case $2 in
    '^TestFirst$'|'^(Test|Fuzz|Example)'|.) printf '%s\n' TestFirst ;;
  esac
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
selected=0
if [[ -z $filter ]]; then
  selected=${FILTER_INNER_ALL:-0}
elif [[ TestFirst =~ $filter ]]; then
  selected=1
fi
[[ -z $skip || ! TestFirst =~ $skip ]] || selected=0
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
    "$wrapper" --shard 0 3 "$work/filter-inner" -test.run='^TestFirst$' "${@:2}"
}
[[ $(filter_wrapper '') == shards=3 ]] || { echo 'declared Go args must not bypass sharding' >&2; exit 1; }
[[ $(filter_wrapper '-^TestOmitted$,-^TestAlsoOmitted$') == shards=3 ]] || { echo 'Bazel exclusions must not bypass sharding' >&2; exit 1; }
[[ $(filter_wrapper '^TestFirst$') == shards=3 ]] || { echo 'Bazel selection lost the shard' >&2; exit 1; }
[[ $(filter_wrapper '-^TestOmitted$,^TestFirst$') == shards=3 ]] || { echo 'Bazel selection with an exclusion lost the shard' >&2; exit 1; }
[[ $(filter_wrapper '' -test.count=2 -test.run '^TestFirst$') == shards=3 ]] || { echo 'caller Go selection lost the shard' >&2; exit 1; }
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
    printf 'command arguments: %s, TESTBRIDGE_TEST_ONLY=%s\n' "$*" "${test_filter:-}" >&2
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
out=$(test_filter='^TestFirst$' unsharded_wrapper) || { echo 'an unsharded run whose --test_filter matched a test failed' >&2; exit 1; }
[[ $out == shards=0 ]]
test_filter='^TestDoesNotExist$' unsharded_fails 'no tests matched filter ^TestDoesNotExist$'
out=$(inner_all=1 unsharded_wrapper -test.skip '^TestOther$') || { echo 'an unsharded run whose -test.skip left a test failed' >&2; exit 1; }
[[ $out == shards=0 ]]
inner_all=1 unsharded_fails '-test.skip ^TestFirst$ skipped every test' -test.skip '^TestFirst$'
unsharded_fails 'no tests matched filter ^TestFirst$' -test.run '^TestFirst$' '-test.skip=^TestFirst$'
out=$(bazel_shards=3 inner_all=1 unsharded_wrapper -test.skip '^TestFirst$') || { echo 'a shard of shard_count whose tests -test.skip skips failed' >&2; exit 1; }
[[ $out == shards=3 ]]
out=$(inner_all=1 test_filter='-^TestOther$' unsharded_wrapper) || { echo 'an unsharded run whose skip-only --test_filter left a test failed' >&2; exit 1; }
[[ $out == shards=0 ]]
inner_all=1 test_filter='-^TestFirst$' unsharded_fails '-test.skip ^TestFirst$ skipped every test'
inner_all=1 test_filter='-^TestFirst$' unsharded_fails '-test.skip ^(TestFirst)$ skipped every test' -test.skip '^TestFirst$'
inner_all=1 test_filter='-^TestFirst$' unsharded_fails '-test.skip ^TestFirst$ skipped every test' '-test.run='
test_filter='-^TestFirst$' unsharded_fails 'no tests matched filter ^TestFirst$' -test.run '^TestFirst$'
out=$(bazel_shards=3 inner_all=1 test_filter='-^TestFirst$' unsharded_wrapper) || { echo 'a shard of shard_count whose tests a skip-only --test_filter skips failed' >&2; exit 1; }
[[ $out == shards=3 ]]
[[ $(test_filter=',' unsharded_wrapper) == shards=0 ]]

cat >"$work/select-inner" <<'SH'
#!/usr/bin/env bash
tests=(TestMine TestOther TestThird)
[[ -z ${SELECT_UNDERSCORE:-} ]] || tests+=("TestWith_Space")
bazel_run=() bazel_skip=()
rest=${TESTBRIDGE_TEST_ONLY:-}
if [[ -n $rest ]]; then
  while :; do
    filter=${rest%%,*}
    if [[ $filter == -* ]]; then bazel_skip+=("${filter#-}"); else bazel_run+=("$filter"); fi
    [[ $rest == *,* ]] || break
    rest=${rest#*,}
  done
fi
printf -v run '%s|' "${bazel_run[@]}"
printf -v skip '%s|' "${bazel_skip[@]}"
run=${run%|} skip=${skip%|} list=''
while (($#)); do
  case $1 in --|-|[!-]*|'') break ;; esac
  flag=${1#-}
  flag=${flag#-}
  case $flag in
    *=*) value=${flag#*=}; flag=${flag%%=*} ;;
    hidden) [[ -n ${SELECT_HIDDEN_FLAG:-} ]] || exit 2; shift; value=$1 ;;
    test.run|test.skip|test.list|test.outputdir|test.count)
      shift
      value=${1?missing flag value} ;;
    test.paniconexit0|test.v) value=true ;;
    *) printf 'unknown flag %s\n' "$1" >&2; exit 2 ;;
  esac
  case $flag in
    test.run) run=$value ;;
    test.skip) skip=$value ;;
    test.list) list=$value ;;
    test.outputdir) [[ $value == -- ]] || exit 2 ;;
  esac
  shift
done
indices=("${!tests[@]}")
if ((${TEST_TOTAL_SHARDS:-0} > 1)); then
  if [[ -n ${TEST_SHARD_STATUS_FILE:-} ]]; then touch "$TEST_SHARD_STATUS_FILE"; fi
  indices=()
  for i in "${!tests[@]}"; do
    if ((i % TEST_TOTAL_SHARDS == TEST_SHARD_INDEX)); then indices+=("$i"); fi
  done
fi
if [[ -n ${LEGION_GO_TEST_INVENTORY:-} ]]; then
  printf '%s' "${SELECT_LIST_NOISE:-}${SELECT_BARE_NOISE:-}"
  printf -v declared '"%s",' "${tests[@]}"
  held=()
  for i in "${indices[@]}"; do held+=("${tests[i]}"); done
  shard=''
  if ((${#held[@]})); then printf -v shard '"%s",' "${held[@]}"; fi
  printf '{"Tests":[%s],"Shard":[%s],"Benchmarks":["BenchmarkMine"],"Flags":{}}\n' \
    "${declared%,}" "${shard%,}" >"$LEGION_GO_TEST_INVENTORY/inventory.json"
  exit 0
fi
if [[ -n $list ]]; then
  [[ '' =~ $list ]] || [[ $? != 2 ]] || { echo 'invalid list regexp' >&2; exit 1; }
  if [[ $list == '.*' && -n ${SELECT_LIST_NOISE:-} ]]; then printf '%s\n' "$SELECT_LIST_NOISE"; fi
  if [[ -n ${SELECT_BARE_NOISE:-} ]]; then printf '%s\n' "$SELECT_BARE_NOISE"; fi
  for i in "${indices[@]}"; do
    name=${tests[i]}
    [[ ! $name =~ $list ]] || printf '%s\n' "$name"
  done
  [[ ! BenchmarkMine =~ $list ]] || printf '%s\n' BenchmarkMine
  exit 0
fi
if [[ ${GO_TEST_WRAP:-} == 0 ]]; then
  echo 'discovery executed the test binary without -test.list' >&2
  exit 1
fi
run=${run//$'\xc2\xa0'/_}

matches() {
  local pattern=$1 path=$2 piece='' brackets=0 parens=0 ch i
  local -a levels=() parts=("$path")
  [[ -z $child ]] || parts+=("$child")
  for ((i=0; i<=${#pattern}; i++)); do
    ch=${pattern:i:1}
    case $ch in
      '[') ((brackets+=1)) ;;
      ']') if ((brackets)); then ((brackets-=1)); fi ;;
      '(') if ((!brackets)); then ((parens+=1)); fi ;;
      ')') if ((!brackets)); then ((parens-=1)); fi ;;
      \\) piece+=${pattern:i:2}; ((i+=1)); continue ;;
    esac
    if [[ -z $ch ]] || { [[ $ch == '|' || $ch == / ]] && ((!brackets && !parens)); }; then
      levels+=("$piece") piece=''
      [[ $ch != / ]] || continue
      local at=0
      while ((at < ${#parts[@]} && at < ${#levels[@]})); do
        [[ ${parts[at]} =~ ${levels[at]} ]] || break
        ((at+=1))
      done
      if ((at == ${#levels[@]})); then return 0; fi
      if ((at == ${#parts[@]})); then return 2; fi
      levels=()
    else
      piece+=$ch
    fi
  done
  return 1
}
ran=() children=()
for i in "${indices[@]}"; do
  name=${tests[i]}
  child=''
  if [[ -n $run ]]; then
    status=0
    matches "$run" "$name" || status=$?
    [[ $status != 1 ]] || continue
  fi
  if [[ -n $skip ]] && matches "$skip" "$name"; then continue; fi
  ran+=("$name")
  if [[ -n ${SELECT_CHILDREN:-} && $name == TestMine ]]; then
    for child in left right; do
      if [[ -n $run ]] && ! matches "$run" "$name"; then continue; fi
      if [[ -n $skip ]] && matches "$skip" "$name"; then continue; fi
      children+=("$child")
    done
  fi
done
[[ -z ${SELECT_EXTRA_CASE:-} ]] || ran+=("$SELECT_EXTRA_CASE")
if [[ -n ${SELECT_CHILDREN:-} ]]; then printf 'children=%s\n' "${children[*]}"; fi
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
  outputs=${select_outputs:-}
  [[ -n $outputs ]] || outputs=$(mktemp -d "$work/select.XXXXXX")
  [[ -z ${select_filter:-} ]] || run_env+=(TESTBRIDGE_TEST_ONLY="$select_filter")
  mkdir -p "$outputs/casecap"
  [[ -z ${bazel_shards:-} ]] || run_env+=(TEST_TOTAL_SHARDS="$bazel_shards" TEST_SHARD_INDEX="${bazel_index:-1}" TEST_SHARD_STATUS_FILE="$outputs/shard")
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
select_runs $'ran=TestMine\nskip=' 3 "${own[@]}" -test.run '^(TestMine|TestOther)$'
select_runs $'ran=\nskip=' 3 "${own[@]}" '-test.run=^TestOther$'
grep -Fq 'filter have no tests in common' "$work/select.err"
if select_wrapper 3 "${own[@]}" -test.run '^TestNothing$' >"$work/select.out" 2>"$work/select.err"; then
  echo 'a caller -test.run that selects no test of the binary passed' >&2
  exit 1
fi
grep -qxF 'wrapper.sh: //fixture:go_test: no tests matched filter ^TestNothing$' "$work/select.err"
select_runs $'ran=TestMine\nskip=' 3 "${own[@]}" -test.run '^(TestMine|TestOther)$/sub'
select_runs $'ran=TestMine\nskip=' 3 "${own[@]}" -test.run '^(TestMine|TestOther)$' -- -test.skip '^(TestMine)$'
select_runs $'ran=TestMine\nskip=' 1 --tagged "$work/tagged-tests" fixture . "$work/select-inner" -test.paniconexit0 -test.run '^(TestMine|TestOther)$'
both=("$work/select-inner" -test.paniconexit0 -test.run '^(TestMine|TestOther)$')
select_runs $'ran=TestMine\nskip=^(TestOther)$' 3 "${both[@]}" -test.run Test -test.skip '^(TestOther)$'
select_filter='-^TestOther$' select_runs $'ran=TestMine\nskip=^TestOther$' 3 "${both[@]}" -test.run Test
skips=("$work/select-inner" -test.paniconexit0 -test.skip '^(TestThird)$')
select_runs $'ran=TestMine\nskip=^(TestOther|TestThird)$' 3 "${skips[@]}" -test.skip '^(TestOther)$'
select_runs $'ran=\nskip=^(TestThird)$' 3 "${skips[@]}" -test.run '^(TestThird)$'
select_runs $'ran=TestOther\nskip=' 1 "$work/select-inner" -test.paniconexit0 -test.run '^TestOther$'
select_filter='^TestMine$' select_runs $'ran=TestMine\nskip=' 3 "${both[@]}"
select_filter='^(TestMine|TestOther)$' select_runs $'ran=TestMine\nskip=' 3 "${own[@]}"
select_filter='^TestOther$' select_runs $'ran=\nskip=' 3 "${own[@]}"
grep -Fq 'filter have no tests in common' "$work/select.err"
select_filter='-^TestOther$' select_runs $'ran=TestMine\nskip=^(TestOther|TestThird)$' 3 "${skips[@]}"
if select_filter='^TestNothing$' select_wrapper 3 "${own[@]}" >"$work/select.out" 2>"$work/select.err"; then
  echo 'a --test_filter that selects no test of the binary passed' >&2
  exit 1
fi
grep -qxF 'wrapper.sh: //fixture:go_test: no tests matched filter ^TestNothing$' "$work/select.err"

failed_rows=0
selection_row() {
  local name=$1
  shift
  if "$@"; then
    printf 'PASS %s\n' "$name"
  else
    printf 'FAIL %s\n' "$name"
    if [[ -f $work/select.out ]]; then cat "$work/select.out"; fi
    if [[ -f $work/select.err ]]; then cat "$work/select.err"; fi
    failed_rows=$((failed_rows + 1))
  fi
}
observe() {
  local want=$1 got=0
  shift
  select_wrapper "$@" >"$work/select.out" 2>"$work/select.err" || got=$?
  if [[ $got != "$want" ]]; then
    printf 'status %s, want %s\n' "$got" "$want"
    return 1
  fi
}
observe_run() {
  local want=$1
  shift
  observe 0 "$@" && grep -qxF "ran=$want" "$work/select.out"
}
observe_children() {
  local want=$1
  shift
  SELECT_CHILDREN=1 observe 0 "$@" && grep -qxF "children=$want" "$work/select.out"
}
disjoint_checked() {
  local outputs="$work/disjoint-checked"
  select_outputs=$outputs WRAPPER_CHECK_STATUS=7 observe 7 \
    3 --check "$work/check" "${own[@]}" -test.run '^TestOther$' &&
    grep -Fq 'failed (status 7)' "$work/select.err" &&
    [[ $(<"$outputs/casecap/go-cases.jsonl") == '{"complete":true}' ]]
}
disjoint_cap() {
  local outputs="$work/disjoint-cap"
  select_outputs=$outputs WRAPPER_CAP_STATUS=9 observe 9 \
    3 "${own[@]}" -test.run '^TestOther$' &&
    [[ $(<"$outputs/casecap/go-cases.jsonl") == '{"complete":true}' ]]
}
disjoint_status() {
  local outputs="$work/disjoint-shard"
  select_outputs=$outputs bazel_shards=3 observe 0 \
    3 "${own[@]}" -test.run '^TestOther$' &&
    [[ -f $outputs/shard ]] &&
    [[ $(<"$outputs/casecap/go-cases.jsonl") == '{"complete":true}' ]]
}
unknown_on_all_shards() {
  local i failed=0
  for i in 0 1 2; do
    if ! { bazel_shards=3 bazel_index=$i observe 1 "$@" &&
      grep -Fq 'no tests matched filter' "$work/select.err"; }; then
      printf 'shard %s did not reject the globally unknown name\n' "$i"
      failed=1
    fi
  done
  return "$failed"
}
observe_bare_listing() {
  SELECT_BARE_NOISE=TestNotDeclared observe 1 0 "$work/select-inner" -test.run '^TestNotDeclared$' &&
    grep -Fq 'no tests matched filter' "$work/select.err" && [[ ! -s $work/select.out ]]
}
observe_unicode() {
  SELECT_UNDERSCORE=1 LC_ALL=C observe_run TestWith_Space 2 "$work/select-inner" \
    -test.run '^TestWith_Space$' -test.run $'^TestWith\xc2\xa0Space$|^TestOther$'
}
observe_foreign() {
  SELECT_EXTRA_CASE=TestThird observe 1 3 "$@" "${own[@]}" -test.run '^TestMine$' &&
    grep -Fq TestThird "$work/select.err"
}
observe_hidden() {
  SELECT_HIDDEN_FLAG=1 observe 2 3 "${own[@]}" -hidden value -test.run '^TestOther$' &&
    grep -Fq -- '-hidden' "$work/select.err"
}
nested=("$work/select-inner" -test.run '^TestMine$/^left$')
nested_skip=("$work/select-inner" -test.skip '^TestMine$/^left$')
select_filter='-^TestOther$' selection_row bazel-exclusion-and-caller-skip \
  observe_run TestMine 0 "$work/select-inner" -test.skip '^TestThird$'
select_filter='^(TestMine|TestOther)$,-^TestOther$' selection_row mixed-bazel-filter-and-caller-skip \
  observe_run TestMine 3 "${both[@]}" -test.skip '^TestThird$'
selection_row empty-caller-skip observe_run 'TestMine TestOther' 3 "${skips[@]}" -test.skip=
select_filter=',^TestOther$' selection_row leading-empty-bazel-inclusion observe_run TestMine 3 "${own[@]}"
select_filter='^TestOther$,' selection_row trailing-empty-bazel-inclusion observe_run TestMine 3 "${own[@]}"
select_filter='-,-^TestOther$' selection_row bare-bazel-exclusion observe 1 0 \
  "$work/select-inner" -test.skip '^TestThird$'
selection_row empty-run-projection observe_run TestMine 3 "${own[@]}" --test.run=
selection_row empty-parent-projection observe_run TestMine 3 "${own[@]}" --test.run '/^sub$'
selection_row disjoint-literal-child-runs-nothing observe_run '' 2 "${nested[@]}" --test.run '^TestMine$/^right$'
selection_row subtest-skip-keeps-parent observe_children right 2 "${nested_skip[@]}" -test.run '^TestMine$/^right$'
selection_row whole-parent-skip-beats-partial-skip observe_run 'TestOther TestThird' \
  2 "${nested_skip[@]}" -test.skip '^TestMine$'
selection_row shorter-nested-skip-beats-partial-skip observe_children right \
  2 "$work/select-inner" -test.skip '^TestMine$/^left$/deep' -test.skip '^TestMine$/^left$'
empty_skip_preserves_order() {
  observe_children '' 2 "$work/select-inner" -test.skip '^TestMine$/^left$|^TestMine$' -test.skip= &&
    grep -qxF 'ran=TestMine TestOther TestThird' "$work/select.out"
}
selection_row empty-caller-skip-preserves-alternative-order empty_skip_preserves_order
list_ignores_noise() {
  SELECT_LIST_NOISE='TestOther is setup output' observe_run TestMine 3 "${own[@]}" -test.run '.*'
}
selection_row listing-ignores-setup-output list_ignores_noise
selection_row stop-at-target-terminator observe_run TestMine 4 "${own[@]}" -- -test.run '^TestOther$'
selection_row stop-at-caller-positional observe_run TestMine 3 "${own[@]}" positional -test.run '^TestOther$'
selection_row preserve-intersection-before-positional observe_run TestMine 3 "${own[@]}" \
  -test.run '^(TestMine|TestOther)$' positional
selection_row consume-terminator-shaped-value observe_run TestMine 3 "${own[@]}" \
  -test.run '^(TestMine|TestOther)$' -test.outputdir --
selection_row disjoint-runs-check disjoint_checked
selection_row disjoint-runs-cap-and-writes-record disjoint_cap
selection_row disjoint-touches-shard-status disjoint_status
selection_row disjoint-validates-full-filter observe 1 3 "${own[@]}" -test.run '^TestOther$/['
selection_row disjoint-validates-other-flags observe 2 3 "${own[@]}" -test.run '^TestOther$' -test.invalid
selection_row unknown-cli-name-fails-every-shard unknown_on_all_shards \
  0 "$work/select-inner" '-test.run=^TestDoesNotExist$'
select_filter='^TestDoesNotExist$' selection_row unknown-bazel-name-fails-every-shard \
  unknown_on_all_shards 0 "$work/select-inner"
bazel_shards=3 selection_row known-name-on-another-shard observe_run '' \
  0 "$work/select-inner" -test.run '^TestMine$'
selection_row declared-bare-output-is-not-a-test \
  observe_bare_listing
selection_row nonbreaking-space-selects-the-owned-name \
  observe_unicode
owned_shard() {
  local outputs="$work/own-shard"
  select_outputs=$outputs observe_run TestOther 0 --shard 1 3 "$work/select-inner" -test.run '^TestOther$' &&
    [[ -f $outputs/shard-tests.txt ]]
}
selection_row wrapper-shard-retains-owner owned_shard
selection_row wrapper-shard-omits-nonowner observe_run '' \
  0 --shard 0 3 "$work/select-inner" -test.run '^TestOther$'
select_filter='^TestMine$' selection_row binary-and-bazel-inclusions \
  observe_run '' 3 "${both[@]}" -test.run '^TestOther$'
select_filter='^TestMine$' selection_row empty-binary-inclusion-keeps-bazel \
  observe_run TestMine 3 "${both[@]}" -test.run=
selection_row owned-child-prefix-with-parent observe_children left \
  2 "$work/select-inner" -test.run '^TestMine$/^le' -test.run '^TestMine$'
selection_row owned-child-alternation-with-parent observe_children 'left right' \
  2 "$work/select-inner" -test.run '^TestMine$/^left$|^TestMine$/^right$' -test.run '^TestMine$'
selection_row owned-three-level-pattern-with-parent observe_run TestMine \
  2 "$work/select-inner" -test.run '^TestMine$/^left$/^deep' -test.run '^TestMine$'
selection_row literal-child-within-owned-prefix observe_children left \
  2 "$work/select-inner" -test.run '^TestMine$/^le' -test.run '^TestMine$/^left$'
selection_row per-parent-child-alternatives observe_run 'TestMine TestOther' \
  2 "$work/select-inner" -test.run '^TestMine$/^left$|^TestOther$/^right$' -test.run '^Test(Mine|Other)$'
merged_skips_keep_parent() {
  observe_children '' 2 "$work/select-inner" -test.skip '^TestMine$/^left$|^TestMine$' -test.skip '^TestThird$' &&
    grep -qxF 'ran=TestMine TestOther' "$work/select.out"
}
selection_row merged-skips-keep-parent merged_skips_keep_parent
selection_row invalid-skips-cannot-cancel observe 1 \
  2 "$work/select-inner" -test.skip '[' -test.skip ']'
selection_row observed-foreign-case-rejected observe_foreign
selection_row observed-foreign-case-rejected-before-check observe_foreign --check "$work/check"
selection_row unreadable-flag-arity-refused observe_hidden

fixture=$PWD/${WRAPPER_SELECTION_FIXTURE:?Bazel sets the fixture runfile}
run_line=$'^\x16?=== RUN +'
no_children_escape() {
  observe 0 3 "$fixture" -test.v -test.run '^TestMine$/^left$' -gate '-test.run=^TestMine$/^right$' &&
    ! grep -Eq "${run_line}TestMine/" "$work/select.out"
}
listing_keeps_real_tests() {
  SELECTION_FIXTURE_LIST_NOISE=1 observe 0 3 "$fixture" -test.v \
    -test.run '^(TestMine|TestOther)$' -test.run '^Test' &&
    grep -Eq "${run_line}TestMine$" "$work/select.out" &&
    grep -Eq "${run_line}TestOther$" "$work/select.out"
}
skip_only_required_cases() {
  local outputs="$work/required-cases" label=//fixture:go_test_shard_1
  mkdir "$outputs"
  printf '{"//fixture:go_test":["TestOther"]}\n' >"$outputs/required.json"
  cat >"$outputs/check" <<'SH'
#!/usr/bin/env bash
set -eu
exec "$WRAPPER_REQUIRED_SCRIPT" --name fixture-check --cases "$WRAPPER_REQUIRED_DECLARATION" \
  --judge "$WRAPPER_REQUIRED_JUDGE" -- "$@"
SH
  chmod +x "$outputs/check"
  WRAPPER_REQUIRED_SCRIPT="$script_dir/required-cases-check.sh" \
    WRAPPER_REQUIRED_DECLARATION="$outputs/required.json" WRAPPER_REQUIRED_JUDGE="$PWD/$WRAPPER_REQUIRED_CASES" \
    XML_OUTPUT_FILE="$outputs/test.xml" GO_TEST_WRAP_TESTV=1 TEST_TARGET=$label \
    select_outputs=$outputs select_filter='-^TestOrdinary$' observe 1 \
    2 --shard 0 2 --check "$outputs/check" "$fixture" -test.skip '^(TestMine)$' &&
    grep -Fq 'a test-name filter, instead of the complete assertions' "$work/select.err"
}
benchmark_keeps_exclusion() {
  select_filter='-^BenchmarkListing$' observe 0 0 "$fixture" \
    '-test.skip=^TestMine$' '-test.run=^$' '-test.bench=^BenchmarkListing$' -test.benchtime=1x &&
    ! grep -Eq $'^\x16?BenchmarkListing' "$work/select.out"
}
tagged_with_empty_owned_run() {
  observe 0 2 --tagged "$work/tagged-tests" fixture . "$fixture" -test.v -test.run= &&
    grep -Eq "${run_line}TestMine$" "$work/select.out" &&
    ! grep -Eq "${run_line}Test(Ordinary|Other)$" "$work/select.out"
}
selection_row bool-usage-name-does-not-hide-caller-filter no_children_escape
selection_row listing-keeps-registered-test-despite-TestMain-output listing_keeps_real_tests
selection_row skip-only-bazel-filter-refused-by-required-cases skip_only_required_cases
selection_row merged-skip-keeps-benchmark-exclusion benchmark_keeps_exclusion
selection_row tagged-with-empty-owned-run tagged_with_empty_owned_run
late_flag_needs_equals() {
  observe 2 0 "$fixture" -late '-test.run=^TestOther$' &&
    grep -Fq -- 'write -late=value' "$work/select.err"
}
selection_row unregistered-value-flag-needs-equals-before-a-dash late_flag_needs_equals
selection_row native-caller-filter-needs-inventory observe 2 0 --native native "$fixture" '-test.run=^TestMine$'
[[ $failed_rows == 0 ]]
