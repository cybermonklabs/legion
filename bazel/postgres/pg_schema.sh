#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "usage: pg_schema.sh MIGRATE DATABASE OUT
Start pg_server.sh's server, run MIGRATE with its socket directory and DATABASE, and write DATABASE to OUT as the SQL that psql loads into an empty database." >&2
  exit 2
fi
migrate=$1 database=$2 out=$3
export RUNFILES_DIR=${RUNFILES_DIR:-$0.runfiles}
case $RUNFILES_DIR in /*) ;; *) RUNFILES_DIR=$PWD/$RUNFILES_DIR ;; esac
work=$(mktemp -d /tmp/pg-schema.XXXXXX)
server=''
stop() {
  local end=$((SECONDS + 10))
  [ -n "$server" ] || return 0
  kill -TERM -- "-$server" 2>/dev/null || return 0
  while kill -0 -- "-$server" 2>/dev/null; do
    ((SECONDS < end)) || { kill -KILL -- "-$server" 2>/dev/null || true; break; }
    sleep 0.05
  done
}
trap 'stop; rm -rf -- "$work"' EXIT
trap 'exit 143' HUP INT TERM
log=$work/server.log
fail() { echo "pg_schema.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

set -m
PORT=5432 TEST_TMPDIR=$work "$RUNFILES_DIR/$PG_SERVER" \
  -c listen_addresses= -c unix_socket_directories="$work" >"$log" 2>&1 &
server=$!
set +m
end=$((SECONDS + 120))
until "$(dirname "$RUNFILES_DIR/$POSTGRES")/pg_isready" -q -h "$work" -p 5432; do
  kill -0 "$server" 2>/dev/null || fail "the server ended before it answered"
  ((SECONDS < end)) || fail "the server did not answer in 120 seconds"
  sleep 0.05
done
"$migrate" "$work" "$database" || fail "$migrate failed"
"$RUNFILES_DIR/$PG_DUMP" -h "$work" -U postgres --no-owner --restrict-key=schema -f "$out" "$database" ||
  fail "pg_dump failed"
