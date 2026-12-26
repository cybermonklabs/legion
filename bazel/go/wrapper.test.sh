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

# The recorder: a run writes its raw marks and what only the run knows, and a target declared as
# recorded whose binary wrote no raw file fails. The action converts nothing.
cat >"$work/record-inner" <<'SH'
#!/bin/sh
if [ "${1:-}" = -test.list ]; then
  printf '%s\n' TestFirst TestSecond
  exit 0
fi
printf '%s\n' "$@" > "$WRAPPER_TEST_WORK/record-args"
if [ -n "${WRAPPER_TEST_WRITES_RAW:-}" ]; then
  printf '{"kind":"test"}\n' > "$LEGION_RECORD_RAW/1234.jsonl"
fi
if [ -n "${WRAPPER_TEST_BLOCKS_RUN_FILE:-}" ]; then
  mkdir "$LEGION_RECORD_RAW/../run.json"
fi
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
SH
chmod +x "$work/record-inner"

record_wrapper() {
  flags=$1
  shift
  env TEST_TIMEOUT=30 TEST_TMPDIR="$work" LEGION_RECORD_TARGET=//fixture:go_test "$@" \
    "$wrapper" $flags "$work/record-inner" -test.count=1
}

rm -rf "$work/outputs/reuse"
record_wrapper ''
[ "$(cat "$work/record-args")" = -test.count=1 ] || { echo 'the inner was given another argument' >&2; exit 1; }
[ ! -e "$work/outputs/reuse/run.json" ] || { echo 'a run that recorded nothing left a run file' >&2; exit 1; }

rm -rf "$work/outputs/reuse"
record_wrapper '' WRAPPER_TEST_WRITES_RAW=1
printf '{"target":"//fixture:go_test","shard":0,"exit":0}\n' > "$work/run-expected"
cmp "$work/run-expected" "$work/outputs/reuse/run.json"
[ -e "$work/outputs/reuse/raw/1234.jsonl" ] || { echo 'the raw marks are not in the undeclared outputs' >&2; exit 1; }

rm -rf "$work/outputs/reuse"
if record_wrapper '' LEGION_RECORD_REQUIRED=1 >"$work/required.out" 2>"$work/required.err"; then
  echo 'a recorded target that wrote no raw file passed' >&2
  exit 1
fi
grep -qF 'is a recorded target and its run wrote no raw file' "$work/required.err"

rm -rf "$work/outputs/reuse"
record_wrapper '' LEGION_RECORD_REQUIRED=1 WRAPPER_TEST_WRITES_RAW=1
cmp "$work/run-expected" "$work/outputs/reuse/run.json"

# A shard names itself in the run file, counted from 1, so that the step which makes the records
# can tell the raw files of one shard from another's.
rm -rf "$work/outputs/reuse"
record_wrapper '--shard 1 3' WRAPPER_TEST_WRITES_RAW=1
printf '{"target":"//fixture:go_test","shard":2,"exit":0}\n' > "$work/shard-expected"
cmp "$work/shard-expected" "$work/outputs/reuse/run.json"

# Raw files with no run file read as a clean run whose exit nobody knows, so a run file that cannot
# be written fails the action. A directory in its place refuses the write whoever runs this test.
rm -rf "$work/outputs/reuse"
if record_wrapper '' WRAPPER_TEST_WRITES_RAW=1 WRAPPER_TEST_BLOCKS_RUN_FILE=1 >"$work/blocked.out" 2>"$work/blocked.err"; then
  echo 'a run whose run file could not be written passed' >&2
  exit 1
fi
grep -qF 'could not write' "$work/blocked.err"
