#!/usr/bin/env bash
set -euo pipefail

if (($# < 7)); then
  echo "usage: pg_filled_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE BASE BUILDER TAR OUT [BUILDER_ARGS ...]" >&2
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 base=$4 builder=$5 tar=$6 out=$7
shift 7
began=$SECONDS
work=$(mktemp -d /tmp/pg-fill.XXXXXXXX)
data=$work/pg-5432
log=$work/server.log
bin=$(dirname -- "$postgres")

trap '[[ ! -f $data/postmaster.pid ]] || "$bin/pg_ctl" -D "$data" -w -m immediate stop >&2 || true; rm -rf -- "$work"' EXIT
fail() { echo "pg_filled_snapshot.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

RUNFILES_DIR=$PWD POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 TEST_TMPDIR=$work \
  PG_SNAPSHOT_ARCHIVE=$base PG_SNAPSHOT_TAR=$tar \
  bash "$launcher" -c listen_addresses= -c unix_socket_directories="$work" \
  -c autovacuum=off -c checkpoint_timeout=1d -c max_wal_size=16GB -c wal_level=minimal -c max_wal_senders=0 \
  -c max_parallel_maintenance_workers=0 -c max_parallel_workers_per_gather=0 \
  >"$log" 2>&1 &
server=$!
end=$((SECONDS + 120))
until "$bin/pg_isready" -q -h "$work" -p 5432; do
  kill -0 "$server" 2>/dev/null || fail "the server ended before it answered"
  ((SECONDS < end)) || fail "the server did not answer in 120 seconds"
  sleep 0.05
done

if ! DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:5432/postgres?host=$work&sslmode=disable" \
  DISPATCH_TEST_BAZEL_TEMPLATE=1 GIT_CONFIG_NOSYSTEM=1 TMPDIR=$work \
  TEST_TMPDIR=$work TEST_SRCDIR="$PWD/$builder.runfiles" TEST_WORKSPACE=_main \
  GO_TEST_RUN_FROM_BAZEL=1 "$builder" "$@"; then
  fail "$builder failed"
fi
"$bin/pg_ctl" -D "$data" -w -m fast stop
"$bin/pg_resetwal" -D "$data"

(cd "$data" && find . -mindepth 1 ! -name postmaster.opts ! -name pgstat.stat ! -name pg_internal.init -print0) |
  LC_ALL=C sort -z |
  "$tar" --zstd -cf "$out" --null --no-recursion -T - --format=ustar --mtime=@0 \
    --uid=0 --gid=0 --uname='' --gname='' -C "$data"
printf 'Filled PostgreSQL snapshot in %d s\n' "$((SECONDS - began))"
