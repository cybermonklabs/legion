#!/usr/bin/env bash
set -euo pipefail

if (($# != 7)); then
  echo "usage: pg_snapshot_check.sh LAUNCHER POSTGRES LOCALE_CTYPE CLOCK BUILDER TAR OUT
After pg_snapshot.sh wrote OUT: restore OUT on a server as a test's service does, build again on a second
server as pg_snapshot.sh builds, and fail unless BUILDER's compare finds the two the same." >&2
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 clock=$PWD/$4 builder=$5 tar=$6 out=$7
FIXED_CLOCK=$("$builder" clock)
export FIXED_CLOCK
work=$(mktemp -d /tmp/pg-snapshot-check.XXXXXXXX)
bin=$(dirname -- "$postgres")
began=$SECONDS

stop() { [[ ! -f $work/$1/pg-5432/postmaster.pid ]] || "$bin/pg_ctl" -D "$work/$1/pg-5432" -w -m immediate stop >&2 || true; }
trap 'stop restored; stop built; rm -rf -- "$work"' EXIT
# postgres_snapshot's stepped_clock, as pg_snapshot.sh has it: the second build's server and the
# builder share the file. The restored server, on the real clock, reads none.
if [[ ${PG_SNAPSHOT_STEPPED_CLOCK:-} == 1 ]]; then
  export FIXED_CLOCK_STEP=$work/clock-step
  printf '\0\0\0\0\0\0\0\0' >"$FIXED_CLOCK_STEP"
fi
fail() {
  echo "pg_snapshot_check.sh: $*" >&2
  for side in restored built; do
    [[ ! -f $work/$side.log ]] || { echo "--- the $side server's log:" >&2; tail -n 40 -- "$work/$side.log" >&2; }
  done
  exit 1
}

# Each server takes pg_server.sh's settings, as server_dispatch's service does, with no TCP. The
# arguments after SIDE are the environment's settings (NAME=VALUE), then the server's own.
start() {
  local side=$1 environment=()
  shift
  while (($#)) && [[ $1 == *=* ]]; do
    environment+=("$1")
    shift
  done
  mkdir -- "$work/$side"
  env "${environment[@]}" RUNFILES_DIR="$PWD" POSTGRES="$postgres" LOCALE_CTYPE="$locale" PORT=5432 TEST_TMPDIR="$work/$side" \
    bash "$launcher" -c listen_addresses= -c unix_socket_directories="$work/$side" "$@" >"$work/$side.log" 2>&1 &
  local server=$! end=$((SECONDS + 120))
  until "$bin/pg_isready" -q -h "$work/$side" -p 5432 -U postgres; do
    kill -0 "$server" 2>/dev/null || fail "the $side server ended before it answered"
    ((SECONDS < end)) || fail "the $side server did not answer in 120 seconds"
    sleep 0.05
  done
}

# The restored server runs on the real clock and the service's settings, as a test's does. The second
# build runs as pg_snapshot.sh's did, on its clock, so the rows it dates by the server's now() are the
# archive's, and with its settings, so no vacuum or analyze the server starts by the time of day
# changes a page count or a statistic. A Bazel test of server_dispatch reads Open's template from an
# archive built so too (DISPATCH_TEST_BAZEL_TEMPLATE).
start restored PG_SNAPSHOT_ARCHIVE="$out" PG_SNAPSHOT_TAR="$tar"
start built LD_PRELOAD="$clock" \
  -c autovacuum=off -c checkpoint_timeout=1d -c max_wal_size=16GB -c wal_level=minimal -c max_wal_senders=0 \
  -c max_parallel_maintenance_workers=0 -c max_parallel_workers_per_gather=0 -c synchronous_commit=on
"$builder" "$work/built" || fail "the second build failed"
"$builder" compare "$work/restored" "$work/built" || fail "the restored archive differs from a second build"
echo "pg_snapshot_check.sh: the restored archive and a second build agree, in $((SECONDS - began)) seconds"
