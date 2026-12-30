#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/wrapper.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/wrapper.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir "$work/clock" "$work/outputs"
mkfifo "$work/ready" "$work/hold"
exec 3<>"$work/ready" 4<>"$work/hold"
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
trap '\''printf "child-term\\n" > "$WRAPPER_TEST_WORK/child"; exit 0'\'' TERM
printf "ready\n" >&3
read -r -u 4
' &
child=$!
trap 'printf "%s\n" after-term; wait "$child"; exit 2' TERM
printf '%s\n' before-term
printf 'ready\n' >&3
wait "$child"
SH
chmod +x "$work/inner" "$work/clock/date" "$work/check" "$work/late-inner"

assert_timeout() {
  local want=$1 got
  shift
  got=$(env PATH="$work/clock:$PATH" TEST_TIMEOUT=300 "$@" "$wrapper" "$work/inner")
  if [ "$got" != "$want" ]; then
    printf 'inner received timeout %s, want %s\n' "$got" "$want" >&2
    exit 1
  fi
}
assert_timeout 21 LEGION_DEADLINE_END=1025
assert_timeout 1 LEGION_DEADLINE_END=995
assert_timeout 300 LEGION_DEADLINE_END=

TEST_UNDECLARED_OUTPUTS_DIR=$work/outputs setsid "$wrapper" --check "$work/check" "$work/late-inner" > "$work/out" &
outer=$!
if ! read -r -t 5 -u 3 || ! read -r -t 5 -u 3; then
  kill -TERM -- "-$outer" 2>/dev/null || true
  wait "$outer" || true
  echo 'inner and its child did not both become ready' >&2
  exit 1
fi
kill -TERM -- "-$outer"
status=0
wait "$outer" || status=$?
[ "$status" = 2 ]
printf '%s\n' before-term after-term > "$work/expected"
cmp "$work/expected" "$work/out"
cmp "$work/expected" "$work/outputs/inner.log"
[ "$(cat "$work/child")" = child-term ]
[ ! -e "$work/check-ran" ]

for want in 0 7; do
  rm -f "$work/check-ran"
  status=0
  TEST_TIMEOUT=30 WRAPPER_CHECK_STATUS=$want TEST_UNDECLARED_OUTPUTS_DIR=$work/outputs \
    "$wrapper" --check "$work/check" "$work/inner" || status=$?
  [ -f "$work/check-ran" ]
  [ "$status" = "$want" ]
done

cat >"$work/filter-inner" <<'SH'
#!/bin/sh
if [ "${1:-}" = -test.list ]; then
  printf '%s\n' TestFirst
  exit 0
fi
printf 'shards=%s\n' "${TEST_TOTAL_SHARDS:-0}"
filter=${TESTBRIDGE_TEST_ONLY:-}
while [ "$#" -gt 0 ]; do
  case $1 in
    -test.run) shift; filter=$1 ;;
    -test.run=*) filter=${1#*=} ;;
  esac
  shift
done
if [ "$filter" = '^TestFirst$' ]; then
  printf '{"case":"TestFirst","status":"pass","seconds":0}\n'
fi >"$LEGION_GO_CASE_RECORD"
printf '{"complete":true}\n' >>"$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/filter-inner"
filter_wrapper() {
  env TEST_TOTAL_SHARDS=0 TEST_TMPDIR="$work" \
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

# The recorder: a run whose runfiles name the label it is recorded for writes its raw marks and what
# only the run knows, and fails where it recorded nothing. Any other run gets nothing of the recorder.
cat >"$work/record-inner" <<'SH'
#!/bin/sh
if [ "${1:-}" = -test.list ]; then
  printf '%s\n' TestFirst TestSecond
  exit 0
fi
printf '%s\n' "${LEGION_RECORD_RAW-none}" "$@" > "$WRAPPER_TEST_WORK/record-given"
if [ -n "${WRAPPER_TEST_WRITES_RAW:-}" ]; then
  printf '{"kind":"test"}\n' > "$LEGION_RECORD_RAW/1234.jsonl"
fi
if [ -n "${WRAPPER_TEST_BLOCKS_RUN_FILE:-}" ]; then
  mkdir "$LEGION_RECORD_RAW/../run.json"
fi
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
exit "${WRAPPER_TEST_EXIT:-0}"
SH
chmod +x "$work/record-inner"
mkdir "$work/fixture"

record_status() {
  want=$1 flags=$2 status=0
  shift 2
  rm -rf "$work/outputs/reuse" "$work/record-given"
  (cd "$work" && env TEST_TIMEOUT=30 TEST_TMPDIR="$work" "$@" "$wrapper" $flags "$work/record-inner" -test.count=1) \
    > "$work/record.out" 2> "$work/record.err" || status=$?
  if [ "$status" != "$want" ]; then
    printf 'a run with the flags "%s" and %s exited %s, want %s:\n' "$flags" "$*" "$status" "$want" >&2
    cat "$work/record.err" >&2
    exit 1
  fi
}
run_file_holds() {
  printf '%s\n' "$1" > "$work/run-expected"
  cmp "$work/run-expected" "$work/outputs/reuse/run.json"
}

record_status 0 ''
printf '%s\n' none -test.count=1 > "$work/given-expected"
cmp "$work/given-expected" "$work/record-given"
[ ! -e "$work/outputs/reuse" ] || { echo 'a run that is not recorded left a reuse directory' >&2; exit 1; }

# The label is the file's and not the public test's: a shard and a <name>_record twin are recorded
# for the test they run.
printf '//fixture:recorded\n' > "$work/fixture/go_test.recorded"
printf '//:recorded\n' > "$work/go_test.recorded"
printf '%s\n' "$work/outputs/reuse/raw" -test.count=1 > "$work/given-expected"
for flags in '' "--check $work/check"; do
  record_status 0 "$flags" WRAPPER_TEST_WRITES_RAW=1
  run_file_holds '{"target":"//fixture:recorded","shard":0,"exit":0}'
  cmp "$work/given-expected" "$work/record-given"
  [ -e "$work/outputs/reuse/raw/1234.jsonl" ] || { echo 'the raw marks are not in the undeclared outputs' >&2; exit 1; }

  record_status 0 "$flags" WRAPPER_TEST_WRITES_RAW=1 LEGION_CASE_CAP_TARGET=//:go_test
  run_file_holds '{"target":"//:recorded","shard":0,"exit":0}'

  record_status 3 "$flags" WRAPPER_TEST_WRITES_RAW=1 WRAPPER_TEST_EXIT=3
  run_file_holds '{"target":"//fixture:recorded","shard":0,"exit":3}'

  record_status 2 "$flags"
  grep -qF '//fixture:go_test is a recorded target and its run wrote no raw file' "$work/record.err"

  # The status of a test binary that failed before its first test began is its own.
  record_status 3 "$flags" WRAPPER_TEST_EXIT=3

  # Raw files with no run file read as a clean run whose exit nobody knows, so a run file that
  # cannot be written fails the action. A directory in its place refuses the write whoever runs
  # this test.
  record_status 2 "$flags" WRAPPER_TEST_WRITES_RAW=1 WRAPPER_TEST_BLOCKS_RUN_FILE=1
  grep -qF 'could not write' "$work/record.err"
done

# A shard names itself in the run file, counted from 1, so that the step which makes the records
# can tell the raw files of one shard from another's.
record_status 0 '--shard 1 3' WRAPPER_TEST_WRITES_RAW=1
run_file_holds '{"target":"//fixture:recorded","shard":2,"exit":0}'

: > "$work/fixture/go_test.recorded"
record_status 2 '' WRAPPER_TEST_WRITES_RAW=1
grep -qF 'could not read fixture/go_test.recorded' "$work/record.err"
