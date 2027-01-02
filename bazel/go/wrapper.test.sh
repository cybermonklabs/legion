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

# A tagged run gives the inner the tag's selector first and tells its check that selector.
cat > "$work/tagged-tests" <<'SH'
#!/bin/sh
[ "$1" = --tag ] && [ "$2" = fixture_tag ] || exit 2
printf '%s\n' '^(TestTagged)$'
SH
cat > "$work/tag-check" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "${GO_TEST_TAG_SELECTOR-unset}" "${@:2}" > "$WRAPPER_TEST_WORK/tag-check.out"
SH
cat > "$work/tagged-inner" <<'SH'
#!/bin/sh
printf '{"case":"TestTagged","status":"pass","seconds":0}\n{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/tagged-tests" "$work/tag-check" "$work/tagged-inner"
mkdir -p "$work/tagged-outputs/casecap"
TEST_TIMEOUT=30 TEST_UNDECLARED_OUTPUTS_DIR="$work/tagged-outputs" \
  "$wrapper" --tagged "$work/tagged-tests" fixture_tag fixture/pkg --check "$work/tag-check" "$work/tagged-inner" -test.paniconexit0 >/dev/null
printf '%s\n' '^(TestTagged)$' -test.run '^(TestTagged)$' -test.paniconexit0 > "$work/tag-check.want"
cmp "$work/tag-check.want" "$work/tag-check.out" || { echo 'the check did not get the tag selector and its -test.run:' >&2; cat "$work/tag-check.out" >&2; exit 1; }

# An untagged run tells its check no tag selector, even when its own environment holds one.
cat > "$work/plain-inner" <<'SH'
#!/bin/sh
printf '{"case":"TestPlain","status":"pass","seconds":0}\n{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/plain-inner"
mkdir -p "$work/plain-outputs/casecap"
GO_TEST_TAG_SELECTOR='^(TestPlain)$' TEST_TIMEOUT=30 TEST_UNDECLARED_OUTPUTS_DIR="$work/plain-outputs" \
  "$wrapper" --check "$work/tag-check" "$work/plain-inner" -test.run '^(TestPlain)$' >/dev/null
printf '%s\n' unset -test.run '^(TestPlain)$' > "$work/plain-check.want"
cmp "$work/plain-check.want" "$work/tag-check.out" || { echo 'an untagged run passed its check an inherited tag selector:' >&2; cat "$work/tag-check.out" >&2; exit 1; }
