#!/usr/bin/env bash
# The health check of //bazel/postgres's servers: the archive's pg_isready against the server's
# port, which exits 0 once the server accepts connections. svcinit runs it until it exits 0 and only
# then starts the test, so the test's first connect finds the server ready.
#
# Usage: pg_ready.sh <port> <runfiles path of the archive's bin/pg_isready>
#   The runfiles are $RUNFILES_DIR's, which svcinit sets, else $TEST_SRCDIR's.
#
# At its first exit 0, when Bazel sets $TEST_UNDECLARED_OUTPUTS_DIR, it appends the server's `start`
# and `healthy` lines to services-start.jsonl there, before svcinit hears that the server is up and
# starts the test: both the seconds from pg_server.sh's exec of postgres to this pass, which is the
# first time anything saw the server accept connections, with the server's pid; pg_server.sh leaves
# both in pg-<port>.started beside the cluster.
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
now=$EPOCHREALTIME

[ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || exit 0
cluster=${TEST_TMPDIR:?pg_ready.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}/pg-$port
if ! read -r server started <"$cluster.started"; then
  echo "pg_ready.sh: a server answers on port $port, and pg_server.sh wrote no $cluster.started" >&2
  exit 1
fi
# Only the first pass writes: svcinit's control API can run the check again later. A pass that
# cannot write the lines gives the claim back and fails, so the next pass, svcinit's first success,
# writes them.
marker=$cluster.timed
if ! (set -o noclobber && : >"$marker") 2>/dev/null; then
  if [ -e "$marker" ]; then
    exit 0
  fi
  echo "pg_ready.sh: cannot create $marker" >&2
  exit 1
fi
us=$((${now/[.,]/} - started))
printf -v seconds '%d.%06d' $((us / 1000000)) $((us % 1000000))
jsonl=$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl
if ! printf '{"service":"postgres","part":"%s","seconds":%s,"pid":%d,"server":"127.0.0.1:%s"}\n' \
  start "$seconds" "$server" "$port" healthy "$seconds" "$server" "$port" >>"$jsonl"; then
  rm -f -- "$marker"
  echo "pg_ready.sh: cannot append the start and healthy lines to $jsonl" >&2
  exit 1
fi
