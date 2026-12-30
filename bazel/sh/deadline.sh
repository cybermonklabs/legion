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
started=$now
from=now
if [ -r /proc/stat ] && { read -r stat </proc/self/stat; } 2>/dev/null; then
  btime=
  while read -r key value _; do
    if [ "$key" = btime ]; then btime=$value; break; fi
  done </proc/stat
  hz=$(getconf CLK_TCK 2>/dev/null) || hz=100
  hops=0
  root=
  while [[ $btime =~ ^[0-9]+$ && $hz =~ ^[1-9][0-9]*$ ]]; do
    read -ra fields <<<"${stat##*) }"
    [[ ${fields[1]:-} =~ ^[0-9]+$ && ${fields[19]:-} =~ ^[0-9]+$ ]] || break
    started=$((btime + fields[19] / hz))
    from=${root:+wrapper}
    from=${from:-oldest}
    parent=${fields[1]}
    [ -z "$root" ] && [ -n "${TEST_TIMEOUT:-}" ] && [ -n "${TEST_TMPDIR:-}" ] && ((parent >= 1 && ++hops <= 64)) || break
    { read -r stat <"/proc/$parent/stat"; } 2>/dev/null || break
    comm=${stat#*(}
    comm=${comm%)*}
    if [[ $comm == linux-sandbox* ]] && ! { : <"/proc/$parent/environ"; } 2>/dev/null; then
      root=$parent
      continue
    fi
    parent_timeout=''
    parent_tmpdir=''
    while IFS= read -r -d '' kv; do
      case $kv in
        TEST_TIMEOUT=*) parent_timeout=${kv#*=} ;;
        TEST_TMPDIR=*) parent_tmpdir=${kv#*=} ;;
      esac
    done < <(grep -zE '^TEST_(TIMEOUT|TMPDIR)=' "/proc/$parent/environ" 2>/dev/null)
    [ -z "$parent_timeout" ] || [ "$parent_timeout" = "$TEST_TIMEOUT" ] || { from=parent; break; }
    [ "$parent_timeout" = "$TEST_TIMEOUT" ] && [ -n "$parent_tmpdir" ] && [[ $TEST_TMPDIR == "$parent_tmpdir" || $TEST_TMPDIR == */"$parent_tmpdir" ]] || break
    case $comm in
      linux-sandbox*) root=$parent ;;
      process-wrapper) ((parent > 1)) && root=$parent || break ;;
      *) ((parent > 1)) || break ;;
    esac
  done
  ((started <= now)) || { started=$now; from=now; }
fi
end=$((started + budget))
if [ -n "${TEST_TIMEOUT:-}" ]; then
  [[ $TEST_TIMEOUT =~ ^(0|[1-9][0-9]*)$ ]] ||
    { printf 'deadline.sh: TEST_TIMEOUT is %s, not whole seconds\n' "$TEST_TIMEOUT" >&2; exit 2; }
  outer=$((started + (TEST_TIMEOUT > lead ? TEST_TIMEOUT - lead : 1)))
  ((outer >= end)) || end=$outer
else
  from=own
fi
if [[ $from == wrapper || $from == own ]] && ((seconds <= lead || ${TEST_TIMEOUT:-seconds} <= lead)); then
  from=short
fi
stamp=${LEGION_ACTION_DEADLINE_MS:-}
if [ -n "$stamp" ]; then
  if ! [[ $stamp =~ ^[1-9][0-9]*$ && $((stamp)) == "$stamp" ]]; then
    echo "deadline.sh: LEGION_ACTION_DEADLINE_MS='$stamp' is not epoch milliseconds: decimal digits with no sign and no leading zero" >&2
    exit 2
  fi
  # test-path.sh counts the stamp from the start of Bazel's runner, about 1 s before its TERM.
  ((stamp / 1000 >= end)) || { end=$((stamp / 1000)); from=action; }
fi
left=$((end - now))
export TEST_TIMEOUT=$((left > 1 ? left : 1))
export LEGION_DEADLINE_FROM=$from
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
