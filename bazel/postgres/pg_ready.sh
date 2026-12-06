#!/usr/bin/env bash
# The health check of //bazel/postgres's servers: the archive's pg_isready against the server's
# port, which exits 0 once the server accepts connections. svcinit runs it until it exits 0 and only
# then starts the test, so the test's first connect finds the server ready.
#
# Usage: pg_ready.sh <port> <runfiles path of the archive's bin/pg_isready>
#   The runfiles are $RUNFILES_DIR's, which svcinit sets, else $TEST_SRCDIR's.
#
# At its first exit 0, when Bazel sets $TEST_UNDECLARED_OUTPUTS_DIR, it appends the server's
# `healthy` line to services-start.jsonl there: the seconds from pg_server.sh's exec of postgres to
# this pass, and the server's pid, both from the file pg_server.sh writes beside the cluster.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: pg_ready.sh <port> <runfiles path of pg_isready>" >&2
  exit 2
fi
port=$1
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "pg_ready.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so pg_isready is not found" >&2
  exit 2
fi

"$runfiles/$2" -h 127.0.0.1 -p "$port" -U postgres

[ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || exit 0
cluster=${TEST_TMPDIR:?pg_ready.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}/pg-$port
now=$EPOCHREALTIME
if ! read -r server started <"$cluster.started"; then
  echo "pg_ready.sh: a server answers on port $port, and pg_server.sh wrote no $cluster.started" >&2
  exit 1
fi
# Only the first pass writes: svcinit's control API can run the check again later.
if ! (set -o noclobber && : >"$cluster.healthy") 2>/dev/null; then
  exit 0
fi
us=$((${now/[.,]/} - started))
printf '{"service":"postgres","part":"healthy","seconds":%d.%06d,"pid":%d}\n' \
  $((us / 1000000)) $((us % 1000000)) "$server" \
  >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
