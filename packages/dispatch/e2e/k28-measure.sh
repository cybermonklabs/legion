#!/usr/bin/env bash
# k28's database time (dispatch://INFRA-2918's plan, "Checks", k28, and T42): each items view of the
# admission eval that e2e/evals-admission.e2e.ts's page opened, measured by `evalbench measure
# items` on the first read after a restart of the server. The row runs it through
# EVALS_K28_MEASURE_CMD, which names this script and the `measure` binary (`go build -o <measure>
# ./internal/dispatch/evals/evalbench/measure` from packages/envoy):
#
#   EVALS_K28_MEASURE_CMD="bash <this checkout>/packages/dispatch/e2e/k28-measure.sh --measure <measure>"
#
# and adds `--pg-log <the stack's statement log> --budget-ms <n> <view file>...` itself.
#
# For each view file, in order, the script starts a server of its own on the stack's database: a
# new process on a port the kernel chooses, started by e2e/run-server.sh with the stack's settings
# from the binary the stack built (packages/envoy/dispatch-e2e, or the DISPATCH_E2E_SERVER_BIN the
# run named), and with no bus, so it runs no Legion intake beside the stack's own. Once that server
# answers /healthz, `measure items` subscribes the view on it once, with the agent bearer
# run-server.sh pins (`e2e-token`, e2e/api.ts's e2eAgentToken), reads that read's statements and
# the parameters they were bound with from the stack's statement log (e2e/harness-postgres.ts's
# DISPATCH_E2E_PG_STATEMENT_LOG), replays each under `explain (analyze, buffers)`, and prints
# `RESULT items ... db_ms=... gzip_bytes=...`, each statement's plan, and a FAIL line where the
# total passes the budget. The script prints measure's lines under a `K28 view <i> of <n> <view>`
# line and stops the server before the next view, so each read is the first after a restart.
#
# Every view is measured whatever the one before it printed. The script exits 1 when a measure
# exited non-zero or a server did not start (which ends the run there, since the next would not
# either), and 2 on a usage error.
#
# Environment: DATABASE_URL, the stack's database (required; measure reads it from a file of mode
# 0600 rather than its command line), and what else run-server.sh reads of the stack:
# FAKE_ENVOY_PORT, FAKE_GITHUB_PORT, FAKE_BROKER_PORT and the rest the row hands on. Under dev
# sign-in, DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY too, set for the whole run before the harness starts:
# Dispatch refuses to start a process beside a live one whose signing keys differ from its own
# (internal/dispatch/processes' ErrKeySetMismatch), and a server under dev sign-in signs with a key
# of its own unless run-server.sh hands it that variable, so without it the stack's server and
# this one could not both run.
set -euo pipefail

usage() {
  echo "usage: k28-measure.sh --measure <measure> --pg-log <statement log> --budget-ms <n> <view file>..." >&2
  exit 2
}

measure="" pg_log="" budget=""
while [ "$#" -gt 0 ]; do
  case $1 in
    --measure | --pg-log | --budget-ms)
      [ "$#" -ge 2 ] || usage
      case $1 in
        --measure) measure=$2 ;;
        --pg-log) pg_log=$2 ;;
        --budget-ms) budget=$2 ;;
      esac
      shift 2
      ;;
    --)
      shift
      break
      ;;
    -*) usage ;;
    *) break ;;
  esac
done
if [ -z "$measure" ] || [ -z "$pg_log" ] || [ -z "$budget" ] || [ "$#" -eq 0 ]; then
  usage
fi
if [ -z "${DATABASE_URL:-}" ]; then
  echo "k28-measure.sh: DATABASE_URL must name the database of the stack measured" >&2
  exit 2
fi
if [ -z "${DISPATCH_E2E_SIGNIN:-}" ] && [ -z "${DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY:-}" ]; then
  echo "k28-measure.sh: DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY is unset, so the stack's server signs with a key of its own, and Dispatch refuses to start a second process beside it with another; set it for the whole run, before the harness starts" >&2
  exit 2
fi
if [ ! -x "$measure" ]; then
  echo "k28-measure.sh: --measure $measure is not an executable file" >&2
  exit 2
fi
if [ ! -f "$pg_log" ]; then
  echo "k28-measure.sh: --pg-log $pg_log is not a file: the stack's Postgres writes it where the run sets DISPATCH_E2E_PG_STATEMENT_LOG (e2e/harness-postgres.ts)" >&2
  exit 2
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
server_bin=${DISPATCH_E2E_SERVER_BIN:-$here/../../envoy/dispatch-e2e}
if [ ! -x "$server_bin" ]; then
  echo "k28-measure.sh: the server binary $server_bin is not an executable file; the stack's run-server.sh builds it" >&2
  exit 2
fi
for view in "$@"; do
  if [ ! -f "$view" ]; then
    echo "k28-measure.sh: the view file $view is not a file" >&2
    exit 2
  fi
done

# The server's own port, chosen by the kernel and read from its listening line, and no bus, so it
# shares neither with the stack's server; two-process mode and a front door are a stack's, too.
unset DISPATCH_E2E_PORT DISPATCH_E2E_SERVER_PORT DISPATCH_E2E_LISTEN_FROM DISPATCH_E2E_PROCESSES \
  DISPATCH_E2E_SERVER_URL DISPATCH_E2E_NATS_URLS

work=$(mktemp -d)
server_pid=""
port=""
# running reports whether the server is still running. `kill -0` cannot say: it reaches a server
# that has exited and not been waited for, too.
running() {
  local state
  state=$(ps -o stat= -p "$server_pid" 2>/dev/null || true)
  state=${state//[[:space:]]/}
  [ -n "$state" ] && [ "${state:0:1}" != Z ]
}
# stop_server stops the server with SIGTERM, as a deployment stops it, and with SIGKILL after 30 s.
stop_server() {
  [ -n "$server_pid" ] || return 0
  kill -TERM "$server_pid" 2>/dev/null || true
  local deadline=$((SECONDS + 30))
  while running && [ "$SECONDS" -lt "$deadline" ]; do
    sleep 0.2
  done
  kill -KILL "$server_pid" 2>/dev/null || true
  wait "$server_pid" 2>/dev/null || true
  server_pid=""
}
trap 'stop_server; rm -rf "$work"' EXIT
(
  umask 077
  printf '%s\n' "$DATABASE_URL" >"$work/database"
  printf '%s\n' e2e-token >"$work/token"
)

# start_server starts the server with its output in $1 and sets port once it serves on it and
# answers /healthz, within two minutes; it returns 1 when the server exits first or does not.
# run-server.sh execs the server itself, so server_pid is the server's.
start_server() {
  DISPATCH_E2E_SERVER_BIN=$server_bin bash "$here/run-server.sh" >"$1" 2>&1 &
  server_pid=$!
  port=""
  local deadline=$((SECONDS + 120))
  while [ -z "$port" ] || ! curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2>/dev/null; do
    if ! running || [ "$SECONDS" -ge "$deadline" ]; then
      return 1
    fi
    sleep 0.2
    if [ -z "$port" ]; then
      # The listening line e2e/harness-listeners.ts reads the port from; sed quits at the first.
      port=$(sed -nE '/msg="dispatch: listening" addr=127\.0\.0\.1:[0-9]+( |$)/{s/.*addr=127\.0\.0\.1:([0-9]+).*/\1/p;q;}' "$1")
    fi
  done
}

status=0
index=0
for view in "$@"; do
  index=$((index + 1))
  printf 'K28 view %d of %d %s\n' "$index" "$#" "$(tr -d '\n' <"$view")"
  log=$work/server-$index.log
  if ! start_server "$log"; then
    echo "FAIL k28-measure.sh: view $index: the server exited, or did not answer /healthz within two minutes; the end of its output:"
    tail -n 40 "$log" | sed 's/^/  /'
    status=1
    break
  fi
  code=0
  "$measure" items -database-file "$work/database" -url "http://127.0.0.1:$port" -token-file "$work/token" \
    -pg-log "$pg_log" -view-file "$view" -budget-ms "$budget" || code=$?
  stop_server
  [ "$code" -eq 0 ] || status=1
done
exit "$status"
