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
now=$(date +%s)
budget=$((seconds > lead ? seconds - lead : 1))
read -r stat </proc/self/stat
read -ra fields <<<"${stat##*) }"
while read -r key value _; do [ "$key" = btime ] && break; done </proc/stat
end=$((value + fields[19] / $(getconf CLK_TCK) + budget))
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
