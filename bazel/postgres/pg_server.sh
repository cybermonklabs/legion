#!/usr/bin/env bash
# The PostgreSQL 18 server of //bazel/postgres:server and :server_pg_stat (itest_service): a new
# cluster in $TEST_TMPDIR, serving the port svcinit assigned on 127.0.0.1 alone.
#
# Its settings are CI's job services' (.github/scripts/postgres-service-settings.sh) and their
# image's defaults: the superuser postgres with the password ci, scram-sha-256 over TCP, UTF8 with
# the locale en_US.utf8, no fsync, full-page writes or synchronous commit, 1030 connections, 10
# prepared transactions, pg_textsearch preloaded and its segment compression off. So a test moved
# off the job's server meets the server it met there. The server listens on no Unix socket: a
# socket's path must fit in 108 bytes, and Bazel's $TEST_TMPDIR is longer than that inside a sandbox.
#
# Usage: PORT=<port> POSTGRES=<runfiles path of the archive's bin/postgres> pg_server.sh [option...]
#   Each option goes on postgres' command line after the settings above, and a later -c wins
#   (server_pg_stat's -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c max_connections=200).
#   initdb and pg_isready are the files beside bin/postgres. The runfiles are $RUNFILES_DIR's, which
#   svcinit sets, else $TEST_SRCDIR's.
#
# Logs stay in Bazel's undeclared outputs when enabled. services-start.jsonl retains the
# initdb/start/healthy timing rows. services-lifecycle.jsonl adds the owning TEST_TARGET,
# executable/digest, PID and kernel start ticks, endpoint, state, readiness and final child exit.
# The shell waits for its child so it can record stop; rules_itest still owns service shutdown.
#
# Scratch host-input capture (.github/scripts/host_inputs.py) requires GitHub Actions and the
# declared LEGION_HOST_INPUTS_CAPTURE=1 opt-in from an admitted owning job. Initdb, the four
# -C readings and the server with its backends then run under an ordinary parent strace -f.
# The server's own PID and start ticks still arrive through the identity pipe before exec, so
# readiness and stop stay bound to postgres. Python receives its real wait status on a private
# pipe and owns/reaps the exact tracer; the shell waits for Python with that native status.
# The reducer writes typed facts without hashes or raw trace; the owning workflow finalizes
# after stop. Without python3 or a tracer that passes its preflight, every command runs natively.
set -euo pipefail

: "${PORT:?pg_server.sh: PORT names no port (the itest_service passes the one svcinit assigned)}"
: "${POSTGRES:?pg_server.sh: POSTGRES names no runfiles path of the archive bin/postgres}"
: "${TEST_TMPDIR:?pg_server.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
case $PORT in
  "" | *[!0-9]*) echo "pg_server.sh: PORT=$PORT is no port number" >&2; exit 2 ;;
esac
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "pg_server.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so the archive is not found" >&2
  exit 2
fi
bin=$(dirname "$runfiles/$POSTGRES")
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$runfiles/_main/scripts/e2e/lib/process-tree.sh"
executable=$(readlink -f "$bin/postgres")
archive=$(dirname "$(dirname "$executable")")
digest=$(sha256sum -- "$executable")
sha256=${digest%% *}
data=$TEST_TMPDIR/pg-$PORT

if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  log=$TEST_UNDECLARED_OUTPUTS_DIR/postgres-$PORT.log
else
  log=/dev/stderr
fi

receipt_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
capture=false
capture_helper=$runfiles/_main/.github/scripts/host_inputs.py
capture_tree=$runfiles/_main/scripts/e2e/lib/process-tree.sh
capture_instance=pg-$PORT-$BASHPID
capture_prefix=$receipt_dir/host-inputs/$capture_instance
if [ "${GITHUB_ACTIONS:-}" = true ] && [ "${LEGION_HOST_INPUTS_CAPTURE:-}" = 1 ] &&
  command -v python3 >/dev/null; then
  capture=true
fi
observe() {
  local phase=$1
  shift
  if [ "$capture" = true ]; then
    python3 -B "$capture_helper" run --phase "$phase" --archive "$archive" \
      --archive-spelling "$(dirname "$bin")" \
      --tree "$capture_tree" --out "$capture_prefix-$phase.json" \
      --context-dir "$TEST_TMPDIR" --instance "$capture_instance" -- "$@"
  else
    "$@"
  fi
}

# The wall clock in microseconds.
now_us() {
  local now=$EPOCHREALTIME
  echo "${now/[.,]/}"
}

# timing <part> <duration in microseconds>: each old timing row names the actual server PID.
timing() {
  [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || return 0
  local us=$2
  printf '{"service":"postgres","part":"%s","seconds":%d.%06d,"pid":%d,"server":"127.0.0.1:%s"}\n' \
    "$1" $((us / 1000000)) $((us % 1000000)) "$server" "$PORT" \
    >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
}

# A cluster of an earlier start on this port (svcinit restarts a service under ibazel) is replaced:
# initdb refuses a directory that is not empty. Its pg-<port>.started and pg_ready.sh's marker
# pg-<port>.timed go with it, so the new server's first passing check writes its own lines.
rm -rf -- "$data" "$data.started" "$data.timed"
rm -f -- "$data.receipt.json" "$data.expected.json"
printf 'ci\n' >"$data.pwfile"
began=$(now_us)
if ! observe initdb "$bin/initdb" -D "$data" -U postgres --pwfile="$data.pwfile" --auth-local=trust \
  --auth-host=scram-sha-256 -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions \
  >>"$log" 2>&1; then
  echo "pg_server.sh: initdb failed; its output is above, or in $log" >&2
  if [ "$log" != /dev/stderr ]; then
    tail -n 20 -- "$log" >&2
  fi
  exit 1
fi
initdb_us=$(($(now_us) - began))

options=(-D "$data" -p "$PORT"
  -c listen_addresses=127.0.0.1 -c unix_socket_directories=
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off
  -c max_connections=1030 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch
  -c pg_textsearch.compress_segments=off
  "$@")
# Ask postgres to parse its effective options, including server_pg_stat's overrides.
connections=$(observe inspect-connections "$executable" "${options[@]}" -C max_connections)
preloads=$(observe inspect-preloads "$executable" "${options[@]}" -C shared_preload_libraries)
compression=$(observe inspect-compression "$executable" "${options[@]}" -C pg_textsearch.compress_segments)
# Before preloads, -C returns this custom boolean's placeholder spelling. Canonicalize it
# through a core boolean GUC's native parser; this -C-only override never reaches the server.
compression=$(observe inspect-boolean "$executable" "${options[@]}" -c "full_page_writes=$compression" -C full_page_writes)
jq -cn --argjson max_connections "$connections" --arg shared_preload_libraries "$preloads" \
  --arg pg_textsearch_compress_segments "$compression" \
  '{max_connections:$max_connections,shared_preload_libraries:$shared_preload_libraries,
    pg_textsearch_compress_segments:$pg_textsearch_compress_segments}' >"$data.expected.json"

# The child reports its own identity through a pipe before exec. Signals during this handoff
# are remembered; no cached PID is ever used for a signal, even if startup has already failed.
pending=
trap 'pending=130' INT
trap 'pending=143' TERM
started=$(now_us)
exec {identity}< <(
  if [ "$capture" = true ]; then
    exec python3 -B "$capture_helper" run --phase postgres-server --archive "$archive" \
      --archive-spelling "$(dirname "$bin")" \
      --tree "$capture_tree" --log "$log" --identity-stdout --context-dir "$TEST_TMPDIR" \
      --out "$capture_prefix-postgres-server.json" --instance "$capture_instance" \
      -- "$executable" "${options[@]}"
  fi
  child=$BASHPID
  ticks=$(proc_start "$child")
  [ -n "$ticks" ] || exit 1
  printf 'identity %s %s\n' "$child" "$ticks"
  exec "$executable" "${options[@]}" >>"$log" 2>&1
)
child=$!
while :; do
  read_status=0
  read -r kind server ticks extra <&"$identity" || read_status=$?
  if [ "$read_status" -eq 0 ]; then
    if [ "$kind" = identity ] && [[ $server =~ ^[1-9][0-9]*$ && $ticks =~ ^[0-9]+$ ]] &&
      [ "${#server}" -le 10 ] && [ "${#ticks}" -le 20 ] && [ "$server" -gt 1 ] && [ -z "$extra" ]; then
      break
    fi
    read_status=1
  fi
  if [ "$read_status" -le 128 ]; then
    wait "$child" || :
    exec {identity}<&-
    echo "pg_server.sh: postgres child reported no process identity" >&2
    exit 1
  fi
done
exec {identity}<&-
started_at[$server]=$ticks
child_status=
# Python owns/reaps its exact tracer; it returns the native child's exit or signal status.
# After native exit, its drain allowance is 0.75s, with no hashing in the stop receipt budget.
wait_native() {
  local waited=0
  wait "$child" || waited=$?
  child_status=$waited
}
finish() {
  local status=$? readiness=not-ready
  trap - EXIT
  trap '' INT TERM
  stop_pid "$server"
  if [ -z "$child_status" ]; then
    wait_native
  fi
  [ ! -e "$data.timed" ] || readiness=passed
  jq -c --arg part stop --arg readiness "$readiness" --argjson exit_code "$child_status" \
    --argjson wrapper_exit_code "$status" \
    '. + {part:$part,readiness:$readiness,exit_code:$exit_code,wrapper_exit_code:$wrapper_exit_code}' \
    "$data.receipt.json" >>"$receipt_dir/services-lifecycle.jsonl" || { [ "$status" -ne 0 ] || status=1; }
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
jq -cn --arg service postgres --arg label "${TEST_TARGET:-}" \
  --arg executable "$executable" --arg sha256 "$sha256" --argjson pid "$server" \
  --arg start_ticks "$ticks" --arg incarnation "$server:$ticks" \
  --arg endpoint "127.0.0.1:$PORT" --arg state_root "$data" \
  '{service:$service,label:$label,executable:$executable,sha256:$sha256,pid:$pid,
    start_ticks:$start_ticks,incarnation:$incarnation,endpoint:$endpoint,state_root:$state_root}' \
  >"$data.receipt.json"
jq -c '. + {part:"launch",readiness:"pending"}' "$data.receipt.json" \
  >>"$receipt_dir/services-lifecycle.jsonl"
# Emit the completed initdb timing once the actual server identity is known, keeping one PID
# across the existing initdb/start/healthy rows without counting launch work as initdb time.
timing initdb "$initdb_us"
printf '%s %s\n' "$server" "$started" >"$data.started"
[ -z "$pending" ] || exit "$pending"
# A trapped signal interrupts this wait before child_status is set, so finish stops and reaps.
wait_native
exit "$child_status"
