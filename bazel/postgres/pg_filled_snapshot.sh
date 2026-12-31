#!/usr/bin/env bash
set -euo pipefail

if (($# != 8)); then
  echo "usage: pg_filled_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE BASE BUILDER TAR OUT ROWS
Start LAUNCHER's server on BASE, a postgres_snapshot archive, run BUILDER on it with
DISPATCH_TEST_DATABASE_URL naming it and DISPATCH_REOPEN_TREES_ROWS_OUT naming ROWS, stop it, and
write its cluster to OUT." >&2
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 base=$4 builder=$5 tar=$6 out=$7 rows=$PWD/$8
work=$(mktemp -d /tmp/pg-fill.XXXXXXXX)
data=$work/pg-5432
log=$work/server.log
built=$work/builder.log
bin=$(dirname -- "$postgres")

trap '[[ ! -f $data/postmaster.pid ]] || "$bin/pg_ctl" -D "$data" -w -m immediate stop >&2 || true; rm -rf -- "$work"' EXIT
fail() { echo "pg_filled_snapshot.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

# The server runs on the time of day, as a test's server does, so the rows the builder writes are
# dated as a test's would be: two writes of one request take two times. Otherwise it runs as
# pg_snapshot.sh's does. pg_server.sh unpacks BASE, refuses a machine of another GNU libc, and keeps
# BASE's made-with-libc in the data directory.
RUNFILES_DIR=$PWD POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 TEST_TMPDIR=$work \
  PG_SNAPSHOT_ARCHIVE=$base PG_SNAPSHOT_TAR=$tar \
  bash "$launcher" -c listen_addresses= -c unix_socket_directories="$work" \
  -c autovacuum=off -c checkpoint_timeout=1d -c max_wal_size=16GB -c wal_level=minimal -c max_wal_senders=0 \
  -c max_parallel_maintenance_workers=0 -c max_parallel_workers_per_gather=0 -c synchronous_commit=on \
  >"$log" 2>&1 &
server=$!
end=$((SECONDS + 120))
until "$bin/pg_isready" -q -h "$work" -p 5432; do
  kill -0 "$server" 2>/dev/null || fail "the server ended before it answered"
  ((SECONDS < end)) || fail "the server did not answer in 120 seconds"
  sleep 0.05
done

# storetest's connection slots need a host in the URL; the host parameter has pgx use the socket.
if ! DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:5432/postgres?host=$work&sslmode=disable" \
  DISPATCH_TEST_BAZEL_TEMPLATE=1 DISPATCH_REOPEN_TREES_ROWS_OUT=$rows "$builder" >"$built" 2>&1; then
  tail -n 200 -- "$built" >&2
  fail "$builder failed; the last lines of its output are above"
fi
[[ -s $rows ]] || fail "$builder wrote no rows to $rows"
"$bin/pg_ctl" -D "$data" -w -m fast stop
# PostgreSQL leaves unset bytes between the records of its log. The stopped cluster needs no record.
"$bin/pg_resetwal" -D "$data"

# Left out, as pg_snapshot.sh leaves them out: the command line, the statistics and the relation
# caches. A server writes each again.
(cd "$data" && find . -mindepth 1 ! -name postmaster.opts ! -name pgstat.stat ! -name pg_internal.init -print0) |
  LC_ALL=C sort -z |
  "$tar" --zstd -cf "$out" --null --no-recursion -T - --format=ustar --mtime=@0 \
    --uid=0 --gid=0 --uname='' --gname='' -C "$data"
