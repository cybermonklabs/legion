#!/usr/bin/env bash
set -euo pipefail

if (($# != 8)); then
  echo "usage: pg_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE CLOCK RUNTIME BUILDER TAR OUT
Start LAUNCHER's server with CLOCK's fixed time, run BUILDER with its socket directory, stop it, and write its cluster to OUT, the same bytes from the same inputs." >&2
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 clock=$PWD/$4 builder=$6 tar=$7 out=$8
mapfile -t runtime <"$5"
if ((${#runtime[@]} != 2)); then
  echo "pg_snapshot.sh: expected the declared GNU libc and PostgreSQL collation versions" >&2
  exit 1
fi
libc=$(LC_ALL=C getconf GNU_LIBC_VERSION)
if [[ $libc != "${runtime[0]}" ]]; then
  printf 'pg_snapshot.sh: executor GNU libc %q differs from declared %q\n' "$libc" "${runtime[0]}" >&2
  exit 1
fi
FIXED_CLOCK=$("$builder" clock)
export FIXED_CLOCK
work=$(mktemp -d /tmp/pg-snapshot.XXXXXXXX)
data=$work/pg-5432
log=$work/server.log
bin=$(dirname -- "$postgres")

trap '[[ ! -f $data/postmaster.pid ]] || "$bin/pg_ctl" -D "$data" -w -m immediate stop >&2 || true; rm -rf -- "$work"' EXIT
fail() { echo "pg_snapshot.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

# Nothing here may write by the time of day or the machine's load: no background vacuum, no timed
# checkpoint or log record, no parallel index build, and no hint bit that waits for a later flush.
LD_PRELOAD=$clock RUNFILES_DIR=$PWD POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 TEST_TMPDIR=$work \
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
if [[ $collation != "${runtime[1]}" ]]; then
  printf 'pg_snapshot.sh: PostgreSQL collation %q differs from declared %q\n' "$collation" "${runtime[1]}" >&2
  exit 1
fi
printf 'PostgreSQL snapshot: %s; collation %s\n' "$libc" "$collation"

"$builder" "$work" || fail "$builder failed"
"$bin/pg_ctl" -D "$data" -w -m fast stop
# PostgreSQL leaves unset bytes between the records of its log. The stopped cluster needs no record.
LD_PRELOAD=$clock "$bin/pg_resetwal" -D "$data"

# Left out: the command line, with this directory's name; the statistics, with their timings; and the
# relation caches, with memory addresses. A server writes each again.
(cd "$data" && find . -mindepth 1 ! -name postmaster.opts ! -name pgstat.stat ! -name pg_internal.init -print0) |
  LC_ALL=C sort -z |
  "$tar" --zstd -cf "$out" --null --no-recursion -T - --format=ustar --mtime=@0 \
    --uid=0 --gid=0 --uname='' --gname='' -C "$data"
