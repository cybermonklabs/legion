#!/usr/bin/env bash
set -uo pipefail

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
lead=5
budget=$((seconds > lead ? seconds - lead : 1))
now=$(date +%s)
if [[ ${LEGION_ACTION_DEADLINE_MS:-} =~ ^[1-9][0-9]*$ ]] && ((LEGION_ACTION_DEADLINE_MS / 1000 - now < budget)); then
  budget=$((LEGION_ACTION_DEADLINE_MS / 1000 - now))
  budget=$((budget > 1 ? budget : 1))
fi
export TEST_TIMEOUT=$budget
LEGION_DEADLINE_END=$((now + budget))
export LEGION_DEADLINE_END

start=$SECONDS
timeout --signal=TERM --kill-after=30s "$seconds" "$@" <&0 &
pid=$!
for signal in TERM INT HUP; do
  # shellcheck disable=SC2064 # each trap sends its own signal, expanded now
  trap "kill -$signal $pid 2>/dev/null" "$signal"
done

status=0
wait "$pid" || status=$?
while [ "$status" -gt 128 ] && kill -0 "$pid" 2>/dev/null; do
  status=0
  wait "$pid" || status=$?
done

if { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && [ $((SECONDS - start)) -ge "$seconds" ]; then
  echo "deadline.sh: $1 ran past its deadline of $seconds s (setup and cleanup included): it was sent TERM at $seconds s, and KILL 30 s later if it still ran" >&2
fi
exit "$status"
