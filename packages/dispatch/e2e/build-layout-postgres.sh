#!/usr/bin/env bash
set -euo pipefail
export TZ=UTC

pgbin=${1%/*}
dispatch=$(realpath "$2")
web_dist=$(realpath "$3")
output=$4
migrate=$(realpath "$5")
LOCPATH=$(realpath "$pgbin/../share/locale")
export LOCPATH LANG=C.UTF-8 LC_ALL=C.UTF-8
connections=$("$(dirname "$dispatch")/connections")
[[ $connections =~ ^[1-9][0-9]*$ ]] || {
  echo "build-layout-postgres.sh: connections printed '$connections', not a positive whole number" >&2
  exit 1
}
settings=(
  "max_connections=$((connections + 3))"
  shared_preload_libraries=pg_textsearch
  pg_textsearch.compress_segments=off
  fsync=off
  full_page_writes=off
  synchronous_commit=off
  shared_buffers=64MB
  jit=off
  max_parallel_workers_per_gather=0
  wal_level=minimal
  max_wal_senders=0
  checkpoint_timeout=60min
  max_wal_size=4GB
)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/layout-pg.XXXXXX")
data="$scratch/pgdata"
options="-p 5432 -h '' -k '$scratch'"
for setting in "${settings[@]}"; do options+=" -c $setting"; done
cleanup() {
  if "$pgbin/pg_ctl" -D "$data" status >/dev/null 2>&1; then
    "$pgbin/pg_ctl" -D "$data" -m fast -w stop >&2
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

"$pgbin/initdb" -D "$data" -U postgres --auth=trust --no-sync -E UTF8 --locale=C.UTF-8
if ! "$pgbin/pg_ctl" -D "$data" -l "$scratch/postgres.log" -w start \
  -o "$options"; then
  cat "$scratch/postgres.log" >&2
  exit 1
fi
psql=("$pgbin/psql" -X -h "$scratch" -p 5432 -U postgres -v ON_ERROR_STOP=1)
"${psql[@]}" -d postgres -c 'create database dispatch_e2e'
"${psql[@]}" -d dispatch_e2e -c 'create extension vector'
env -i PATH="$PATH" TZ=UTC LANG=C.UTF-8 LC_ALL=C.UTF-8 LOCPATH="$LOCPATH" \
  bash "$migrate" "$dispatch" "postgresql://postgres@/dispatch_e2e?host=$scratch&port=5432&sslmode=disable" \
  "$web_dist" DISPATCH_PARENT_STATUS_RULE_PROJECTS=
"$pgbin/pg_ctl" -D "$data" -m fast -w stop
tar -C "$data" --exclude=./postmaster.opts -cf "$output" .
