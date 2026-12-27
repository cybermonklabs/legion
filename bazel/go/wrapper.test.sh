#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/wrapper.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/wrapper.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/_main/bazel/sh"
ln -s "${TEST_SRCDIR:?}/_main/bazel/sh/runtime.sh" "$work/_main/bazel/sh/runtime.sh"
for entry in "$TEST_SRCDIR"/*; do
  [ "${entry##*/}" = _main ] || ln -s "$entry" "$work/${entry##*/}"
done
if [ -d "$TEST_SRCDIR/_main/bazel/sh/runtime" ]; then
  ln -s "$TEST_SRCDIR/_main/bazel/sh/runtime" "$work/_main/bazel/sh/runtime"
fi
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

if [ "$(uname -s)" = Linux ]; then
  declared_bash=("$TEST_SRCDIR"/*dispatch_script_shells/root/usr/bin/bash)
  [ "${#declared_bash[@]}" = 1 ]
  export EXPECTED_BASH_ELF=${declared_bash[0]}
  [ -x "$EXPECTED_BASH_ELF" ]
  [ "$work/_main/bazel/sh/runtime/bin/bash" -ef "$EXPECTED_BASH_ELF" ]
  cat >"$work/bash-env" <<'SH'
if [ ! /proc/$$/exe -ef "$EXPECTED_BASH_ELF" ]; then
  printf 'check used the host Bash\n' >&2
  exit 91
fi
SH
  env PATH=/usr/bin:/bin BASH_ENV="$work/bash-env" TEST_TIMEOUT=30 \
    "$wrapper" "$work/inner"
  env PATH=/usr/bin:/bin BASH_ENV="$work/bash-env" TEST_TIMEOUT=30 \
    "$wrapper" --check "$work/check" "$work/inner"
fi
