#!/usr/bin/env bash
# The action of postgres_cluster (bazel/postgres/cluster.bzl): starts pg_server.sh's server on a new
# cluster, has the writer write into it, writes into the cluster the settings pg_server.sh starts
# its server with, stops the server and archives the cluster. An archive keeps the cluster's empty
# directories, which the server needs at its start, and its modes.
set -euo pipefail

if [ "$#" -ne 6 ]; then
  echo "usage: pg_cluster.sh <out archive> <pg_server> <runfiles path of bin/postgres> <runfiles path of C.utf8/LC_CTYPE> <url variable> <writer>" >&2
  exit 2
fi
out=$1
pg_server=$2
postgres=$3
locale_ctype=$4
url_variable=$5
writer=$6
runfiles=$PWD/$pg_server.runfiles
bin=$(dirname "$runfiles/$postgres")
port=5432

# The server listens on a Unix socket in work alone, so the action needs no network; work is under
# /tmp because a socket's path holds at most 107 bytes, and the action's own directory is deeper.
work=$(mktemp -d /tmp/pg-cluster.XXXXXX)
server=
cleanup() {
  if [ -n "$server" ]; then
    kill -KILL "$server" 2>/dev/null || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT

TEST_TMPDIR=$work PORT=$port POSTGRES=$postgres LOCALE_CTYPE=$locale_ctype RUNFILES_DIR=$runfiles \
  "$pg_server" -c listen_addresses= -c "unix_socket_directories=$work" 2>"$work/server.log" &
server=$!
until "$bin/pg_isready" -q -h "$work" -p "$port" -U postgres; do
  if ! kill -0 "$server" 2>/dev/null; then
    server=
    echo "pg_cluster.sh: the server stopped before it answered; its output:" >&2
    cat -- "$work/server.log" >&2
    exit 1
  fi
  sleep 0.1
done

if ! env "$url_variable=postgres://postgres@/postgres?host=$work&port=$port" "$writer"; then
  echo "pg_cluster.sh: the writer $writer failed; the server's output:" >&2
  cat -- "$work/server.log" >&2
  exit 1
fi

# A server started on a copy of the cluster (pg_cluster_server.sh) reads these from
# postgresql.auto.conf, so pg_server.sh stays the one place its settings are written.
psql=("$bin/psql" -X -q -v ON_ERROR_STOP=1 -h "$work" -p "$port" -U postgres -d postgres)
"${psql[@]}" -At -c "select format('alter system set %s = %L;', name, setting) from pg_settings
  where source = 'command line' and name not in ('port', 'listen_addresses', 'unix_socket_directories')" |
  "${psql[@]}" -f -

kill -INT "$server"
wait "$server"
server=
tar -cf - -C "$work/pg-$port" . >"$out"
