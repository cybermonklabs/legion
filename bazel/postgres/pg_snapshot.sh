#!/usr/bin/env bash
set -euo pipefail

if (($# != 7 && $# != 11)); then
  echo "usage: pg_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE CLOCK BUILDER TAR OUT [BASE RUNNER WORKSPACE MANIFEST]
Build a migrated cluster at the fixed time, or run a fixture builder on BASE at the wall clock."
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 clock=$PWD/$4 builder=$5 tar=$6 out=$7
libc=$(LC_ALL=C getconf GNU_LIBC_VERSION)
base= runner= workspace= manifest=
if (($# == 11)); then
  base=$8 runner=$9 workspace=${10} manifest=${11}
  clock=
else
  FIXED_CLOCK=$("$builder" clock)
  export FIXED_CLOCK
fi
work=$(mktemp -d /tmp/pg-snapshot.XXXXXXXX)
data=$work/pg-5432
log=$work/server.log
bin=$(dirname -- "$postgres")

trap '[[ ! -f $data/postmaster.pid ]] || "$bin/pg_ctl" -D "$data" -w -m immediate stop >&2 || true; rm -rf -- "$work"' EXIT
fail() { echo "pg_snapshot.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

# Turn off maintenance and parallel workers in both build modes. The migrated
# snapshot additionally runs on the fixed clock so its bytes can be reproduced.
LD_PRELOAD=$clock RUNFILES_DIR=$PWD POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 TEST_TMPDIR=$work \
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

collation=$("$bin/psql" -XAtq -h "$work" -U postgres -d postgres -v ON_ERROR_STOP=1 -c \
  "select concat_ws('|', datlocprovider, datcollate, pg_database_collation_actual_version(oid))
     from pg_database where datname = current_database()")
if [[ $collation != "c|en_US.utf8|${libc#glibc }" ]]; then
  printf 'pg_snapshot.sh: PostgreSQL collation %q does not have the version of this machine, %q\n' "$collation" "$libc" >&2
  exit 1
fi
printf 'PostgreSQL snapshot: %s; collation %s\n' "$libc" "$collation"

if [[ -n $runner ]]; then
  bash "$runner" "$work" "$postgres" "$builder" "$workspace" "$manifest" || fail "$runner failed"
else
  "$builder" "$work" || fail "$builder failed"
fi
"$bin/pg_ctl" -D "$data" -w -m fast stop
# PostgreSQL leaves unset bytes between the records of its log. The stopped cluster needs no record.
LD_PRELOAD=$clock "$bin/pg_resetwal" -D "$data"
# pg_server.sh reads it before it starts a copy. The archive holds the file's mode.
(umask 077 && printf '%s\n' "$libc" >"$data/made-with-libc")

# Left out: the command line, with this directory's name; the statistics, with their timings; and the
# relation caches, with memory addresses. A server writes each again.
(cd "$data" && find . -mindepth 1 ! -name postmaster.opts ! -name pgstat.stat ! -name pg_internal.init -print0) |
  LC_ALL=C sort -z |
  "$tar" --zstd -cf "$out" --null --no-recursion -T - --format=ustar --mtime=@0 \
    --uid=0 --gid=0 --uname='' --gname='' -C "$data"
