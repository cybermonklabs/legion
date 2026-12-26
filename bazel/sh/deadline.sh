#!/bin/sh
# shellcheck shell=bash
legion_runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
if [ -n "${TEST_SRCDIR:-}${RUNFILES_DIR:-}${TEST_TARGET:-}${RUNFILES_MANIFEST_FILE:-}" ] || [ -d "$legion_runfiles" ]; then
  # shellcheck source=/dev/null
  . "$legion_runfiles/_main/bazel/sh/runtime.sh" || exit
  legion_bash_bootstrap "$@"
elif [ -z "${BASH_VERSION:-}" ] || [ "${BASH##*/}" = sh ]; then
  exec bash "$0" "$@"
fi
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
export TEST_TIMEOUT=$budget
LEGION_DEADLINE_END=$(($(date +%s) + budget))
export LEGION_DEADLINE_END
export LEGION_DEADLINE_BUDGET=$((seconds > lead ? seconds - lead : 1))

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
