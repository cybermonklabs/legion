#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "usage: pg_state.sh MIGRATE DATABASE OUT
Start pg_server.sh's server, run MIGRATE with its socket directory and DATABASE, stop the server, and write its data directory to OUT, a tar." >&2
  exit 2
fi
migrate=$1 database=$2 out=$3
export RUNFILES_DIR=${RUNFILES_DIR:-$0.runfiles}
case $RUNFILES_DIR in /*) ;; *) RUNFILES_DIR=$PWD/$RUNFILES_DIR ;; esac
# A socket's path has 107 bytes, which the action's own directory can fill.
work=$(mktemp -d /tmp/pg-state.XXXXXX)
server=''
trap '[ -z "$server" ] || kill -INT "$server" 2>/dev/null || true; wait; rm -rf -- "$work"' EXIT
log=$work/server.log
fail() { echo "pg_state.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

# With no TCP address, the port only names the socket.
PORT=5432 TEST_TMPDIR=$work "$RUNFILES_DIR/$PG_SERVER" \
  -c listen_addresses= -c unix_socket_directories="$work" -c wal_recycle=off >"$log" 2>&1 &
server=$!
end=$((SECONDS + 120))
until "$(dirname "$RUNFILES_DIR/$POSTGRES")/pg_isready" -q -h "$work" -p 5432; do
  kill -0 "$server" 2>/dev/null || fail "the server ended before it answered"
  ((SECONDS < end)) || fail "the server did not answer in 120 seconds"
  sleep 0.05
done
"$migrate" "$work" "$database" || fail "$migrate failed"
kill -TERM "$server"
wait "$server" || fail "the server did not stop cleanly"
server=''
"$RUNFILES_DIR/$TAR" -cf "$out" --exclude=./postmaster.opts -C "$work/pg-5432" .
