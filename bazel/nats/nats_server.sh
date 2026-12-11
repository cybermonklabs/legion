#!/usr/bin/env bash
# One NATS server on svcinit's client and monitoring ports. State and loopback claims stay in
# this test's directory; the log and startup receipt are Bazel undeclared outputs when enabled.
set -euo pipefail

: "${CLIENT_PORT:?nats_server.sh: CLIENT_PORT names no port}"
: "${MONITOR_PORT:?nats_server.sh: MONITOR_PORT names no port}"
: "${NATSD:?nats_server.sh: NATSD names no runfiles path of natsd}"
: "${TEST_TMPDIR:?nats_server.sh: TEST_TMPDIR is unset}"
for port in "$CLIENT_PORT" "$MONITOR_PORT"; do
  case $port in
    *[!0-9]*) echo "nats_server.sh: $port is no port number" >&2; exit 2 ;;
  esac
  if [ "${#port}" -gt 5 ] || ((10#$port < 1 || 10#$port > 65535)); then
    echo "nats_server.sh: $port is outside the port range 1..65535" >&2
    exit 2
  fi
done
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "nats_server.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set" >&2
  exit 2
fi
executable=$(readlink -f "$runfiles/$NATSD")
if [ ! -x "$executable" ]; then
  echo "nats_server.sh: NATSD is not executable: $runfiles/$NATSD" >&2
  exit 2
fi
mode=jetstream
for argument in "$@"; do
  case $argument in
    -core-only | -core-only=true) mode=core ;;
    -core-only=false) mode=jetstream ;;
  esac
done
data=$TEST_TMPDIR/nats-$CLIENT_PORT
handoff=$TEST_TMPDIR/nats-monitor-$MONITOR_PORT
mkdir -p -- "$data/store" "$data/claims"
chmod 700 "$data/claims"
# A restarted process keeps its JetStream store but gets its own first-healthy receipt.
rm -f -- "$handoff.timed"
log=/dev/stderr
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  log=$TEST_UNDECLARED_OUTPUTS_DIR/nats-$CLIENT_PORT.log
  digest=$(sha256sum -- "$executable")
  sha256=${digest%% *}
  jq -cn --arg service nats --arg mode "$mode" --arg part launch --argjson pid "$$" \
    --arg executable "$executable" --arg sha256 "$sha256" \
    --arg client "127.0.0.1:$CLIENT_PORT" --arg monitor "127.0.0.1:$MONITOR_PORT" \
    --arg state_root "$data" \
    '{service:$service,mode:$mode,part:$part,pid:$pid,executable:$executable,sha256:$sha256,client:$client,monitor:$monitor,state_root:$state_root}' \
    >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
fi
started=${EPOCHREALTIME/[.,]/}
printf '%s %s %s %s\n' "$$" "$started" "$CLIENT_PORT" "$mode" >"$handoff.started"
exec "$runfiles/$NATSD" -a 127.0.0.1 -p "$CLIENT_PORT" -m "$MONITOR_PORT" \
  -store_dir "$data/store" -claim-dir "$data/claims" "$@" >>"$log" 2>&1
