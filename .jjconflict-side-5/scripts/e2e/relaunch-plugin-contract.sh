#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every role of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
export LEGION_TEST_OMP="$LEGION_OMP_PATH"

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

evidence=${RELAUNCH_PLUGIN_CONTRACT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-relaunch-plugin-contract-evidence.XXXXXXXX")}
mkdir -p "$evidence"

driver_nats=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-relaunch-plugin-contract-nats.XXXXXXXX")
driver_nats_pid=""
stop_driver_nats() {
  local status=$?
  if [ -n "$driver_nats_pid" ] && kill -0 "$driver_nats_pid" 2>/dev/null; then
    kill -TERM "$driver_nats_pid" 2>/dev/null || true
    wait "$driver_nats_pid" 2>/dev/null || true
  fi
  rm -rf "$driver_nats"
  exit "$status"
}
trap stop_driver_nats EXIT
begin "the driver's nats-server"
nats_version=v2.15.4 work=$driver_nats require_nats_server
driver_nats_log="$evidence/nats-driver.log"
: >"$driver_nats_log"
"$nats_bin" -js -a 127.0.0.1 -p -1 -m -1 -sd "$driver_nats/store" >>"$driver_nats_log" 2>&1 &
driver_nats_pid=$!
for _ in $(seq 1 120); do
  grep -q 'Server is ready' "$driver_nats_log" && break
  kill -0 "$driver_nats_pid" 2>/dev/null || fail "it exited at startup; see $driver_nats_log"
  sleep 0.5
done
grep -q 'Server is ready' "$driver_nats_log" || fail "it was not ready within 60s; see $driver_nats_log"
client_port=$(awk -F: '/Listening for client connections on/ {print $NF; exit}' "$driver_nats_log")
monitor_port=$(awk -F: '/Starting http monitor on/ {print $NF; exit}' "$driver_nats_log")
[ -n "$client_port" ] && [ -n "$monitor_port" ] || fail "its log names no client port or no monitoring port; see $driver_nats_log"
export LEGION_TEST_NATS_URL="nats://127.0.0.1:$client_port"
export LEGION_TEST_NATS_MONITOR_URL="http://127.0.0.1:$monitor_port"
export LEGION_E2E_NATS_BIN=$nats_bin
clear_driver_env
note "JetStream on $LEGION_TEST_NATS_URL, monitoring on $LEGION_TEST_NATS_MONITOR_URL, log $driver_nats_log"
pass

set +e
(
  set -e
  live_daemon_proof 'relaunch plugin contract' relaunch-plugin-contract \
    TestARelaunchSpeaksTheDaemonsContractAndAPodThatSpeaksItInstallsNothingLive "$evidence" 40m
)
status=$?
set -e
exit "$status"
