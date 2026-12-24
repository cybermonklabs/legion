#!/usr/bin/env bash
set -euo pipefail

launcher=$1
postgres=$2
locale=$3
builder=$4
tar=$5
output=$6
scratch=$(mktemp -d /tmp/dispatch-pg.XXXXXXXX)
data=$scratch/pg-5432
pg_ctl=$(dirname -- "$postgres")/pg_ctl

cleanup() {
  if [ -f "$data/postmaster.pid" ]; then
    "$pg_ctl" -D "$data" -w -m fast stop || true
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT

RUNFILES_DIR=$PWD POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 \
  TEST_TMPDIR=$scratch TEST_UNDECLARED_OUTPUTS_DIR=$scratch PG_BUILD_SOCKET_DIR=$scratch \
  bash "$launcher" || { cat "$scratch/postgres-5432.log" >&2; exit 1; }
"$builder" "$scratch"
"$pg_ctl" -D "$data" -w -m fast stop

# The postmaster writes a new options file on startup; this one contains build paths.
"$tar" -czf "$output" --exclude './postmaster.opts' -C "$data" .
