#!/usr/bin/env bash
# The server of a postgres_server given a cluster: PostgreSQL 18 on a copy of the postgres_cluster
# archive CLUSTER names (bazel/postgres/cluster.bzl), in place of the new cluster pg_server.sh
# makes. The cluster holds the settings pg_server.sh starts its server with (pg_cluster.sh writes
# them into it), so this names only where the server listens. The data directory, its start line
# and the timing lines are pg_server.sh's, which pg_ready.sh reads.
set -euo pipefail

: "${PORT:?pg_cluster_server.sh: PORT names no port (the itest_service passes the one svcinit assigned)}"
: "${POSTGRES:?pg_cluster_server.sh: POSTGRES names no runfiles path of the archive bin/postgres}"
: "${LOCALE_CTYPE:?pg_cluster_server.sh: LOCALE_CTYPE names no compiled locale input}"
: "${CLUSTER:?pg_cluster_server.sh: CLUSTER names no runfiles path of a postgres_cluster archive}"
: "${CLUSTER_TAR:?pg_cluster_server.sh: CLUSTER_TAR names no runfiles path of the tar executable}"
: "${TEST_TMPDIR:?pg_cluster_server.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
case $PORT in
  "" | *[!0-9]*) echo "pg_cluster_server.sh: PORT=$PORT is no port number" >&2; exit 2 ;;
esac
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "pg_cluster_server.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so the archive is not found" >&2
  exit 2
fi
bin=$(dirname "$runfiles/$POSTGRES")
# The cluster's databases collate in en_US.utf8, which each backend loads from the pinned locales.
case $LOCALE_CTYPE in
  */C.utf8/LC_CTYPE) export LOCPATH="$runfiles/${LOCALE_CTYPE%/C.utf8/LC_CTYPE}" ;;
  *) echo "pg_cluster_server.sh: LOCALE_CTYPE does not name C.utf8/LC_CTYPE" >&2; exit 2 ;;
esac
data=$TEST_TMPDIR/pg-$PORT
server=$$

if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  log=$TEST_UNDECLARED_OUTPUTS_DIR/postgres-$PORT.log
else
  log=/dev/stderr
fi

now_us() {
  local now=$EPOCHREALTIME
  echo "${now/[.,]/}"
}

timing() {
  [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || return 0
  local us=$(($(now_us) - $2))
  printf '{"service":"postgres","part":"%s","seconds":%d.%06d,"pid":%d,"server":"127.0.0.1:%s"}\n' \
    "$1" $((us / 1000000)) $((us % 1000000)) "$server" "$PORT" \
    >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
}

rm -rf -- "$data" "$data.started" "$data.timed"
began=$(now_us)
mkdir -m 0700 -- "$data"
"$runfiles/$CLUSTER_TAR" -xf "$runfiles/$CLUSTER" -C "$data"
timing copy "$began"

started=$(now_us)
printf '%s %s\n' "$server" "$started" >"$data.started"

exec "$bin/postgres" -D "$data" -p "$PORT" -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  "$@" >>"$log" 2>&1
