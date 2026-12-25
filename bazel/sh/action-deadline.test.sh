#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
test_path=$script_dir/test-path.sh
deadline=$script_dir/deadline.sh
bash=$(command -v bash)
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/action-deadline.XXXXXX")
trap 'rm -rf "$work"' EXIT
export ACTION_DEADLINE_TEST_WORK=$work
unset LEGION_ACTION_DEADLINE_MS

fail() {
  printf '%s\n' "$*" >&2
  exit 1
}

mkdir "$work/clock"
cat >"$work/clock/date" <<'SH'
#!/usr/bin/env bash
[ "$#" = 1 ] && [ "$1" = +%s ] || exit 2
printf '%s\n' 1000
SH
chmod +x "$work/clock/date"

assert_budget() {
  local want=$1 got
  shift
  got=$(env PATH="$work/clock:$PATH" "$@" \
    "$bash" "$deadline" 60 "$bash" -c 'printf "%s %s\n" "$TEST_TIMEOUT" "$LEGION_DEADLINE_END"')
  [ "$got" = "$want" ] || fail "deadline.sh 60 with ${*:-no action deadline} gave TEST_TIMEOUT and LEGION_DEADLINE_END $got, want $want"
}
assert_budget '55 1055'
assert_budget '30 1030' LEGION_ACTION_DEADLINE_MS=1030999
assert_budget '55 1055' LEGION_ACTION_DEADLINE_MS=1080000
assert_budget '1 1001' LEGION_ACTION_DEADLINE_MS=999000
assert_budget '55 1055' LEGION_ACTION_DEADLINE_MS=

assert_refused() {
  local value=$1 status=0 output
  rm -f "$work/ran"
  output=$(env PATH="$work/clock:$PATH" LEGION_ACTION_DEADLINE_MS="$value" \
    "$bash" "$deadline" 60 "$bash" -c 'touch "$ACTION_DEADLINE_TEST_WORK/ran"' 2>&1) || status=$?
  if [ "$status" != 2 ] || [ -e "$work/ran" ] || [[ $output != *"LEGION_ACTION_DEADLINE_MS='$value'"* ]]; then
    fail "deadline.sh 60 with LEGION_ACTION_DEADLINE_MS='$value' exited $status and wrote '$output', want it refused (2), naming the value, before its command ran"
  fi
}
for value in 01030999 +1030999 1030.999 soon 0 -1 99999999999999999999; do
  assert_refused "$value"
done

mkdir -p "$work/tools/test" "$work/runner"
setup=$work/tools/test/test-setup.sh
cat >"$setup" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "${EPOCHREALTIME/[.,]/}" >"$ACTION_DEADLINE_TEST_WORK/setup-started"
[ -z "${ACTION_DEADLINE_TEST_SETUP_PAUSE:-}" ] || sleep "$ACTION_DEADLINE_TEST_SETUP_PAUSE"
"$@"
status=$?
exit "$status"
SH
ln -s "$bash" "$work/runner/process-wrapper"
print_stamp='printf "%s\n" "${LEGION_ACTION_DEADLINE_MS:-unset}"'

run_action() {
  local runner=$1 timeout=$2 pause=$3
  rm -f "$work/stamp" "$work/stderr" "$work/forking" "$work/setup-started"
  TEST_TIMEOUT=$timeout "$runner" -c '
    sleep "$1"
    printf "%s\n" "${EPOCHREALTIME/[.,]/}" >"$ACTION_DEADLINE_TEST_WORK/forking"
    "${@:2}"
    exit "$?"' _ "$pause" "$bash" "$setup" "$bash" "$test_path" "$bash" -c "$print_stamp" \
    >"$work/stamp" 2>"$work/stderr"
  stamp=$(<"$work/stamp")
  stderr=$(<"$work/stderr")
}

start_ms() {
  [[ $stamp =~ ^[1-9][0-9]*$ ]] || fail "the test got LEGION_ACTION_DEADLINE_MS=$stamp, want epoch milliseconds; test-path.sh wrote: $stderr"
  printf '%s\n' $((stamp - $1 * 1000 + 1000))
}

if ((BASH_VERSINFO[0] >= 5)) && [ -r /proc/uptime ] && [ -r "/proc/$$/stat" ]; then
  launched=${EPOCHREALTIME/[.,]/}
  run_action "$work/runner/process-wrapper" 60 1
  took=$((${EPOCHREALTIME/[.,]/} - launched))
  start=$(start_ms 60)
  forking=$(($(<"$work/forking") / 1000))
  earliest=$(((launched - took) / 1000 - 21))
  latest=$((forking - 1000 + 50))
  if ((start < earliest || start > latest)); then
    fail "under process-wrapper the stamp counts from $start, want from the runner's start, between $earliest (the launch less the $((took / 1000)) ms the action took, which bound a pause between test-path.sh's clock read and its /proc/uptime read, less 10 ms for each of /proc/uptime and the start ticks and 1 ms for the stamp's whole milliseconds) and $latest; test-setup.sh started at $(($(<"$work/setup-started") / 1000))"
  fi
  [ -z "$stderr" ] || fail "under process-wrapper test-path.sh wrote: $stderr"

  launched=${EPOCHREALTIME/[.,]/}
  run_action "$bash" 60 1
  took=$((${EPOCHREALTIME/[.,]/} - launched))
  start=$(start_ms 60)
  earliest=$((($(<"$work/forking") - took) / 1000 - 21))
  started=$(($(<"$work/setup-started") / 1000))
  if ((start < earliest || start > started + 50)); then
    fail "under an unknown runner the stamp counts from $start, want from test-setup.sh's start, between $earliest (the fork less the $((took / 1000)) ms the action took, less 10 ms for each of /proc/uptime and the start ticks and 1 ms for the stamp's whole milliseconds) and $((started + 50))"
  fi
  [[ $stderr == 'test-path.sh: '* ]] || fail "under an unknown runner test-path.sh wrote '$stderr', want its warning"
else
  for runner in "$work/runner/process-wrapper" "$bash"; do
    run_action "$runner" 60 0
    [ "$stamp" = unset ] || fail "where test-path.sh cannot read a start (bash $BASH_VERSION, or /proc unreadable), under ${runner##*/} it exported the stamp $stamp, want none"
    [ -z "$stderr" ] || fail "where test-path.sh cannot read a start (bash $BASH_VERSION, or /proc unreadable), under ${runner##*/} it wrote: $stderr"
  done
fi

LEGION_ACTION_DEADLINE_MS=1766246445123 run_action "$bash" 60 0
[ "$stamp" = 1766246445123 ] || fail "with LEGION_ACTION_DEADLINE_MS=1766246445123 already set, as a test-path.sh that a test runs itself finds it, the test got $stamp, want 1766246445123 kept"
[ -z "$stderr" ] || fail "with LEGION_ACTION_DEADLINE_MS already set, under an unknown runner, test-path.sh wrote: $stderr"

run_action "$work/runner/process-wrapper" 1 2
[ "$stamp" = unset ] || fail "an action that spent more than its TEST_TIMEOUT before test-path.sh got the stamp $stamp, want none"
[ -z "$stderr" ] || fail "an action past its TEST_TIMEOUT: test-path.sh wrote: $stderr"

ACTION_DEADLINE_TEST_SETUP_PAUSE=2 run_action "$bash" 1 0
[ "$stamp" = unset ] || fail "under an unknown runner, a test-setup.sh that spent more than its TEST_TIMEOUT before test-path.sh got the stamp $stamp, want none"
[ -z "$stderr" ] || fail "under an unknown runner, test-path.sh exported no stamp and wrote: $stderr; want its warning only with a stamp"

run_action "$work/runner/process-wrapper" soon 0
[ "$stamp" = unset ] || fail "TEST_TIMEOUT=soon gave the stamp $stamp, want none"

mkfifo "$work/go" "$work/done"
exec 5<>"$work/done"
(
  TEST_TIMEOUT=60 "$bash" -c '
    read -r _ <"$1"
    "${@:2}" >"$ACTION_DEADLINE_TEST_WORK/stamp" 2>"$ACTION_DEADLINE_TEST_WORK/stderr"
    printf "done\n" >"$ACTION_DEADLINE_TEST_WORK/done"' _ "$work/go" "$bash" "$test_path" "$bash" -c "$print_stamp" &
)
printf 'go\n' >"$work/go"
read -r -t 30 -u 5 _ || fail "test-path.sh, with no test-setup.sh above it, did not end in 30 s"
[ "$(<"$work/stamp")" = unset ] || fail "with no test-setup.sh above it test-path.sh exported the stamp $(<"$work/stamp"), want none"
[ ! -s "$work/stderr" ] || fail "with no test-setup.sh above it test-path.sh wrote: $(<"$work/stderr")"
