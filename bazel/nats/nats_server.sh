#!/usr/bin/env bash
# One NATS server on svcinit's client and monitoring ports, with test-owned state and claims.
# Startup timings remain in services-start.jsonl; lifecycle receipts also record its final stop.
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
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$runfiles/_main/scripts/e2e/lib/process-tree.sh"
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
rm -f -- "$handoff.timed" "$handoff.started" "$handoff.receipt.json"
log=/dev/stderr
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  log=$TEST_UNDECLARED_OUTPUTS_DIR/nats-$CLIENT_PORT.log
fi
digest=$(sha256sum -- "$executable")
sha256=${digest%% *}
pending=
trap 'pending=130' INT
trap 'pending=143' TERM
started=${EPOCHREALTIME/[.,]/}
# Capture the child's own kernel identity before exec, without polling or a PID-only signal.
exec {identity}< <(
  child=$BASHPID
  ticks=$(proc_start "$child")
  [ -n "$ticks" ] || exit 1
  printf '%s %s\n' "$child" "$ticks"
  exec "$executable" -a 127.0.0.1 -p "$CLIENT_PORT" -m "$MONITOR_PORT" \
    -store_dir "$data/store" -claim-dir "$data/claims" "$@" >>"$log" 2>&1
)
child=$!
while :; do
  read_status=0
  read -r server ticks <&"$identity" || read_status=$?
  [ "$read_status" -ne 0 ] || break
  if [ "$read_status" -le 128 ]; then
    wait "$child" || :
    echo "nats_server.sh: natsd child reported no process identity" >&2
    exit 1
  fi
done
exec {identity}<&-
started_at[$server]=$ticks
receipt_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
child_status=
finish() {
  local status=$? readiness=not-ready
  trap - EXIT
  trap '' INT TERM
  stop_pid "$server"
  if [ -z "$child_status" ]; then
    child_status=0
    wait "$child" || child_status=$?
  fi
  [ ! -e "$handoff.timed" ] || readiness=passed
  jq -c --arg part stop --arg readiness "$readiness" --argjson exit_code "$child_status" \
    --argjson wrapper_exit_code "$status" \
    '. + {part:$part,readiness:$readiness,exit_code:$exit_code,wrapper_exit_code:$wrapper_exit_code}' \
    "$handoff.receipt.json" >>"$receipt_dir/services-lifecycle.jsonl" || { [ "$status" -ne 0 ] || status=1; }
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
jq -cn --arg service nats --arg label "${TEST_TARGET:-}" --arg mode "$mode" \
  --arg executable "$executable" --arg sha256 "$sha256" --argjson pid "$server" \
  --arg start_ticks "$ticks" --arg incarnation "$server:$ticks" \
  --arg endpoint "127.0.0.1:$CLIENT_PORT" --arg client "127.0.0.1:$CLIENT_PORT" \
  --arg monitor "127.0.0.1:$MONITOR_PORT" --arg state_root "$data" \
  '{service:$service,label:$label,mode:$mode,executable:$executable,sha256:$sha256,pid:$pid,
    start_ticks:$start_ticks,incarnation:$incarnation,endpoint:$endpoint,client:$client,
    monitor:$monitor,state_root:$state_root}' >"$handoff.receipt.json"
jq -c '. + {part:"launch",readiness:"pending"}' "$handoff.receipt.json" \
  >>"$receipt_dir/services-lifecycle.jsonl"
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  jq -c '. + {part:"launch"}' "$handoff.receipt.json" \
    >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
fi
printf '%s %s %s %s\n' "$server" "$started" "$CLIENT_PORT" "$mode" >"$handoff.started"
[ -z "$pending" ] || exit "$pending"
# A trapped signal interrupts this wait before child_status is set, so finish stops and reaps.
if wait "$child"; then child_status=0; else child_status=$?; fi
exit "$child_status"
