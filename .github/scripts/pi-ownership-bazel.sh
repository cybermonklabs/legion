#!/usr/bin/env bash
# Scratch --bazel hook. The native executor already validated membership,
# selection, workflow and run identity and wrote invocation.json/targets.txt.
# This shell, not bazel-shards or a wrapper PID, owns the measured Bazel child.
set -euo pipefail
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
out=${PI_OWNERSHIP_OUT:?}
COMMAND='test'
startup=()
flags=()
# Install cancellation/restoration before preparation or any restriction.
# shellcheck source=.github/scripts/pi-ownership-pilot.sh
source .github/scripts/pi-ownership-pilot.sh
if [ "$pilot_capture_only" = true ]; then
  STARTUP_FLAGS=$(python3 .github/scripts/pi-control-observation.py bind --out "$out" -- "$@")
else
  STARTUP_FLAGS=$(python3 .github/scripts/pi-ownership-pilot.py bind-invocation --out "$out" -- "$@")
fi
while [ "$#" -gt 0 ] && [ "$1" != test ]; do
  startup+=("$1")
  shift
done
[ "$#" -ge 2 ] && [ "$1" = test ] && [ "$2" = --config=ci ]
shift 2
flags=("$@")
export STARTUP_FLAGS
pilot_prepare
if [ "$pilot_capture_only" != true ]; then pilot_enter; fi
# Publish this actual client's PID and kernel start ticks atomically before
# exec; pidfd-stop additionally verifies it is still this shell's direct child.
pilot_launch_starting=true
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
sh -c "$record_pid_sh" record-pid "$pilot_proof/test-client.identity" \
  "$PI_OWNERSHIP_REAL_BAZEL" "${startup[@]}" "$COMMAND" --config=ci "${flags[@]}" &
pilot_test_pid=$!
pilot_wait
