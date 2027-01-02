#!/usr/bin/env bash
set -uo pipefail

if [[ -n ${LEGION_COMMAND_CASE:-} ]]; then
  report_runner=$LEGION_COMMAND_CASE
  unset LEGION_COMMAND_CASE
  if [[ -n ${XML_OUTPUT_FILE:-} ]]; then
    # shellcheck source=bazel/sh/command-result.sh
    source "${TEST_SRCDIR:?}/$report_runner"
    command_result_start
    trap 'command_result_finish "$?"; exit "$?"' EXIT
  fi
fi

usage='usage: deadline.sh <seconds> <command> [<argument>...]'
if [ "$#" -lt 2 ]; then
  echo "$usage" >&2
  exit 2
fi
seconds=$1
shift
if ! [[ $seconds =~ ^[1-9][0-9]*$ ]]; then
  echo "deadline.sh: the deadline '$seconds' is not a whole number of seconds above 0; $usage" >&2
  exit 2
fi
# shellcheck disable=SC2034 # command-result.sh records it as the command case's limit
command_result_deadline=$seconds
lead=5
now=$(date +%s)
budget=$((seconds > lead ? seconds - lead : 1))
end=$((now + budget))
stamp=${LEGION_ACTION_DEADLINE_MS:-}
if [ -n "$stamp" ]; then
  if ! [[ $stamp =~ ^[1-9][0-9]*$ && $((stamp)) == "$stamp" ]]; then
    echo "deadline.sh: LEGION_ACTION_DEADLINE_MS='$stamp' is not epoch milliseconds: decimal digits with no sign and no leading zero" >&2
    exit 2
  fi
  ((stamp / 1000 - (lead - 1) >= end)) || end=$((stamp / 1000 - (lead - 1)))
fi
left=$((end - now))
export TEST_TIMEOUT=$((left > 1 ? left : 1))
export LEGION_DEADLINE_END=$end
export LEGION_DEADLINE_BUDGET=$budget

start=$SECONDS
timeout --signal=TERM --kill-after=30s "$seconds" "$@" <&0 &
pid=$!
cancellations=0
for signal in TERM INT HUP; do
  # shellcheck disable=SC2064 # each trap sends its own signal, expanded now
  trap "cancellations=\$((cancellations + 1)); kill -$signal $pid 2>/dev/null || :" "$signal"
done

restore_posix=0
if shopt -oq posix; then
  restore_posix=1
  set +o posix
fi
while :; do
  before_wait=$cancellations
  status=0
  wait "$pid" || status=$?
  if [ "$status" -le 128 ] || [ "$cancellations" -eq "$before_wait" ]; then
    break
  fi
done
if [ "$restore_posix" -ne 0 ]; then
  set -o posix
fi
if [ "$status" -ne 0 ] || [ "$cancellations" -ne 0 ]; then
  kill -KILL -- "-$pid" 2>/dev/null || :
fi

if { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && [ $((SECONDS - start)) -ge "$seconds" ]; then
  echo "deadline.sh: $1 ran past its deadline of $seconds s (setup and cleanup included): it was sent TERM at $seconds s, and KILL 30 s later if it still ran" >&2
fi
exit "$status"
