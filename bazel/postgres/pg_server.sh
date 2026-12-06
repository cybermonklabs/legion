#!/usr/bin/env bash
# The PostgreSQL 18 server of //bazel/postgres:server and :server_pg_stat (itest_service): a new
# cluster in $TEST_TMPDIR, serving the port svcinit assigned on 127.0.0.1 alone.
#
# Its settings are CI's job services' (.github/scripts/postgres-service-settings.sh) and their
# image's defaults: the superuser postgres with the password ci, scram-sha-256 over TCP, UTF8 with
# the locale en_US.utf8, no fsync, full-page writes or synchronous commit, 1015 connections and 10
# prepared transactions. So a test moved off the job's server meets the server it met there. The
# server listens on no Unix socket: a socket's path must fit in 108 bytes, and Bazel's
# $TEST_TMPDIR is longer than that inside a sandbox.
#
# Usage: PORT=<port> POSTGRES=<runfiles path of the archive's bin/postgres> pg_server.sh [option...]
#   Each option goes on postgres' command line after the settings above, and a later -c wins
#   (server_pg_stat's -c shared_preload_libraries=pg_stat_statements -c max_connections=200).
#   initdb and pg_isready are the files beside bin/postgres. The runfiles are $RUNFILES_DIR's, which
#   svcinit sets, else $TEST_SRCDIR's.
#
# The log of initdb and of the server is $TEST_UNDECLARED_OUTPUTS_DIR/postgres-<port>.log when Bazel
# sets that directory, so the job's bazel-bep-* artifact keeps it, and this script's stderr
# otherwise. When the directory is set, this script appends two lines to its
# services-start.jsonl, each one JSON object {"service", "part", "seconds", "pid"}: `initdb`, the
# seconds initdb took, and `start`, the seconds from the exec of postgres to its first answer to
# pg_isready. pid is the server's: this script's own, which postgres takes over at the exec.
# pg_ready.sh writes the `healthy` line of the same server.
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
data=$TEST_TMPDIR/pg-$PORT
server=$$

if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  log=$TEST_UNDECLARED_OUTPUTS_DIR/postgres-$PORT.log
else
  log=/dev/stderr
fi

# The wall clock in microseconds.
now_us() {
  local now=$EPOCHREALTIME
  echo "${now/[.,]/}"
}

# timing <part> <start in microseconds>: the line of one part, from its start to now.
timing() {
  [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || return 0
  local us=$(($(now_us) - $2))
  printf '{"service":"postgres","part":"%s","seconds":%d.%06d,"pid":%d}\n' \
    "$1" $((us / 1000000)) $((us % 1000000)) "$server" \
    >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
}

# A cluster of an earlier start on this port (svcinit restarts a service under ibazel) is replaced:
# initdb refuses a directory that is not empty.
rm -rf -- "$data"
printf 'ci\n' >"$data.pwfile"
began=$(now_us)
if ! "$bin/initdb" -D "$data" -U postgres --pwfile="$data.pwfile" --auth-local=trust \
  --auth-host=scram-sha-256 -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions \
  >>"$log" 2>&1; then
  echo "pg_server.sh: initdb failed; its output is above, or in $log" >&2
  if [ "$log" != /dev/stderr ]; then
    tail -n 20 -- "$log" >&2
  fi
  exit 1
fi
timing initdb "$began"

# The watch for the `start` line asks pg_isready until the server answers, the server ends, or 60
# seconds (the health check's limit) pass, and it always exits 0. It runs under a subshell that
# exits at once, so it is no child of postgres: the postmaster reaps every child of its own, and
# it takes a child it did not fork that exits with a status above 1 for a crashed backend and
# restarts the cluster. Its output goes to the server's log, so it holds none of svcinit's pipes.
started=$(now_us)
printf '%s %s\n' "$server" "$started" >"$data.started"
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  (
    (
      deadline=$((started + 60000000))
      while kill -0 "$server" 2>/dev/null && [ "$(now_us)" -lt "$deadline" ]; do
        if "$bin/pg_isready" -q -h 127.0.0.1 -p "$PORT" -U postgres; then
          timing start "$started"
          break
        fi
        sleep 0.02
      done
      exit 0
    ) </dev/null >>"$log" 2>&1 &
  )
fi

exec "$bin/postgres" -D "$data" -p "$PORT" \
  -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
  -c max_connections=1015 -c max_prepared_transactions=10 \
  "$@" >>"$log" 2>&1
