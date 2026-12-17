#!/usr/bin/env bash
# Tests for `harness-pool.sh`: a harness starts with SIGINT and SIGQUIT at their defaults,
# so a bash harness can trap the signals it sends to the program it tests.
#
# Run from anywhere: .github/scripts/harness-pool.test.sh
# CI runs it as //.github/scripts:harness_pool_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

pool="$script_dir/harness-pool.sh"
work=$(mktemp -d)
cleanup() {
  local session
  for session in "$work"/*/pool/*.session; do
    if [[ -e $session ]]; then
      pkill -KILL -s "$(< "$session")" 2> /dev/null || true
    fi
  done
  pkill -KILL -f -- "$work/" 2> /dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

fresh() {
  export HARNESS_POOL_DIR="$work/$1/pool"
  mkdir -p "$work/$1"
}

run_wait() {
  status=0
  out=$(timeout 60 "$pool" wait 2>&1) || status=$?
}

echo "case: a harness starts with SIGINT and SIGQUIT at their defaults, as a step's shell does"
fresh signals
export HARNESS_POOL_SLOTS=2
# The step's shell queues it with `&` and no job control, which starts a command with both
# ignored; a bash harness could then not trap the INT it sends what it tests. Each harness traps
# the one signal and sends it to itself: the trap runs only if the signal reached it at its
# default. (This reads the behaviour, not /proc/self/status's SigIgn line, which gVisor leaves out.)
# shellcheck disable=SC2016 # the harness, not this shell, expands these
"$pool" start int bash -c 'trap "echo trapped INT; exit 0" INT; kill -INT $$; sleep 5; echo no INT trap ran; exit 1'
# shellcheck disable=SC2016
"$pool" start quit bash -c 'trap "echo trapped QUIT; exit 0" QUIT; kill -QUIT $$; sleep 5; echo no QUIT trap ran; exit 1'
run_wait
check "the harness's INT trap ran" "$(contains "$out" '^trapped INT$')"
check "and the other's QUIT trap" "$(contains "$out" '^trapped QUIT$')"
check "both pass" "$(is "$status" 0)"

summary "the harness pool"
