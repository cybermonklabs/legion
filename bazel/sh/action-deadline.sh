#!/usr/bin/env bash
# Prints the LEGION_ACTION_DEADLINE_MS of the test that runs it: the epoch milliseconds 1 s before
# Bazel's TERM. Bazel arms its timer just after it starts the test's runner, so the stamp counts the
# test's timeout from the runner's start.
#
# The timeout is the TEST_TIMEOUT that test-setup.sh started with, since a service runner takes the
# time its services took to start off the variable, and deadline.sh sets it to a budget.
#
# It prints nothing, and exits 0, where it cannot read a start or a timeout, as outside Bazel, or
# where the timeout has passed: such a test runs with no stamp.
#
# It is a script to run, not to source: bazel/go/wrapper.sh runs under a POSIX sh, and EPOCHREALTIME
# needs bash 5.
set -uo pipefail

((BASH_VERSINFO[0] >= 5)) || exit 0
pid=$$ setup='' timeout='' comm='' warning='' ticks_per_second=100
while [[ $pid =~ ^[1-9][0-9]*$ ]] && IFS= read -r stat 2>/dev/null <"/proc/$pid/stat"; do
  read -ra fields <<<"${stat##*)}"
  argument=''
  { IFS= read -r -d '' _ && IFS= read -r -d '' argument; } 2>/dev/null <"/proc/$pid/cmdline"
  if [[ $argument == *tools/test/test-setup.sh ]]; then
    setup=$pid
    break
  fi
  pid=${fields[1]:-}
done
[ -n "$setup" ] || exit 0
while IFS= read -r -d '' variable; do
  if [[ $variable == TEST_TIMEOUT=* ]]; then
    timeout=${variable#*=}
    break
  fi
done 2>/dev/null <"/proc/$setup/environ"
[[ $timeout =~ ^[1-9][0-9]*$ ]] || exit 0

runner=${fields[1]:-}
IFS= read -r comm 2>/dev/null <"/proc/$runner/comm"
anchor=$runner
if [[ $comm != linux-sandbox && $comm != process-wrapper ]]; then
  anchor=$setup
  warning="action-deadline.sh: the parent of test-setup.sh, process $runner ($comm), is neither linux-sandbox nor process-wrapper, so LEGION_ACTION_DEADLINE_MS counts from test-setup.sh's own start"
fi
IFS= read -r stat 2>/dev/null <"/proc/$anchor/stat" || exit 0
read -ra fields <<<"${stat##*)}"
started=${fields[19]:-}
now=${EPOCHREALTIME/[.,]/}
read -r uptime _ 2>/dev/null </proc/uptime || exit 0
[[ $started =~ ^[0-9]+$ && $uptime =~ ^[0-9]+\.[0-9][0-9]$ ]] || exit 0
spent=$((10#${uptime/./} * 10 - started * 1000 / ticks_per_second))
((spent >= 0 && spent <= timeout * 1000)) || exit 0
[ -z "$warning" ] || printf '%s\n' "$warning" >&2
echo $((now / 1000 - spent + timeout * 1000 - 1000))
