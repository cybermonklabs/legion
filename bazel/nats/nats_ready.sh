#!/usr/bin/env bash
# svcinit polls this check until the recorded process is healthy in the requested JetStream mode.
# The first success records startup latency and a lifecycle receipt before the test can connect.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: nats_ready.sh <monitor_port> <mode: jetstream|core>" >&2
  exit 2
fi
port=$1
mode=$2
case $port in
  "" | *[!0-9]*) echo "nats_ready.sh: $port is no port number" >&2; exit 2 ;;
esac
if [ "${#port}" -gt 5 ] || ((10#$port < 1 || 10#$port > 65535)); then
  echo "nats_ready.sh: $port is outside the port range 1..65535" >&2
  exit 2
fi
case $mode in
  jetstream | core) ;;
  *) echo "nats_ready.sh: mode must be jetstream or core" >&2; exit 2 ;;
esac
health=$(curl --noproxy '*' --fail --silent --show-error --max-time 2 "http://127.0.0.1:$port/healthz")
jq -e '.status == "ok" and (.error == null)' <<<"$health" >/dev/null
jetstream=$(curl --noproxy '*' --fail --silent --show-error --max-time 2 "http://127.0.0.1:$port/jsz")
if [ "$mode" = core ]; then
  jq -e '.disabled == true and (.error == null)' <<<"$jetstream" >/dev/null
else
  jq -e '.disabled != true and (.error == null) and (.config | type == "object")' <<<"$jetstream" >/dev/null
fi
now=${EPOCHREALTIME/[.,]/}

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?nats_ready.sh: TEST_SRCDIR is unset}}
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$runfiles/_main/scripts/e2e/lib/process-tree.sh"
handoff=${TEST_TMPDIR:?nats_ready.sh: TEST_TMPDIR is unset}/nats-monitor-$port
if ! read -r server started client recorded_mode <"$handoff.started"; then
  echo "nats_ready.sh: a server answers on port $port, but $handoff.started is missing" >&2
  exit 1
fi
if [ "$recorded_mode" != "$mode" ]; then
  echo "nats_ready.sh: startup mode $recorded_mode differs from expected mode $mode" >&2
  exit 1
fi
receipt=$handoff.receipt.json
incarnation=$(jq -er .incarnation "$receipt")
incarnation_pid "$incarnation" >/dev/null
marker=$handoff.timed
if ! (set -o noclobber && : >"$marker") 2>/dev/null; then
  if [ -e "$marker" ]; then
    exit 0
  fi
  echo "nats_ready.sh: cannot create $marker" >&2
  exit 1
fi
us=$((now - started))
printf -v seconds '%d.%06d' $((us / 1000000)) $((us % 1000000))
receipt_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
if ! jq -c '. + {part:"healthy",readiness:"passed"}' "$receipt" \
  >>"$receipt_dir/services-lifecycle.jsonl"; then
  rm -f -- "$marker"
  echo "nats_ready.sh: cannot append the readiness receipt" >&2
  exit 1
fi
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  jsonl=$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl
  if ! printf '{"service":"nats","mode":"%s","part":"%s","seconds":%s,"pid":%d,"client":"127.0.0.1:%s","monitor":"127.0.0.1:%s"}\n' \
    "$mode" start "$seconds" "$server" "$client" "$port" \
    "$mode" healthy "$seconds" "$server" "$client" "$port" >>"$jsonl"; then
    rm -f -- "$marker"
    echo "nats_ready.sh: cannot append start and healthy lines to $jsonl" >&2
    exit 1
  fi
fi
