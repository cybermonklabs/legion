#!/usr/bin/env bash
set -euo pipefail

launcher=$1
postgres=$2
locale=$3
builder=$4
tar=$5
output=$6
mapfile -t runtime <"$7"
if (( ${#runtime[@]} != 2 )); then
  echo "pg_snapshot.sh: expected the declared GNU libc and PostgreSQL collation versions" >&2
  exit 1
fi
libc=$(LC_ALL=C getconf GNU_LIBC_VERSION)
if [[ $libc != "${runtime[0]}" ]]; then
  printf 'pg_snapshot.sh: executor GNU libc %q differs from declared %q\n' "$libc" "${runtime[0]}" >&2
  exit 1
fi
scratch=$(mktemp -d /tmp/dispatch-pg.XXXXXXXX)
data=$scratch/pg-5432
bin=$(dirname -- "$postgres")
pg_ctl=$bin/pg_ctl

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

collation=$("$bin/psql" -XAtq -h "$scratch" -U postgres -d postgres -v ON_ERROR_STOP=1 -c \
  "select concat_ws('|', datlocprovider, datcollate, pg_database_collation_actual_version(oid))
     from pg_database where datname = current_database()")
if [[ $collation != "${runtime[1]}" ]]; then
  printf 'pg_snapshot.sh: PostgreSQL collation %q differs from declared %q\n' "$collation" "${runtime[1]}" >&2
  exit 1
fi
printf 'PostgreSQL snapshot: %s; collation %s\n' "$libc" "$collation"

"$builder" "${@:8}" "$scratch"
"$pg_ctl" -D "$data" -w -m fast stop

# The postmaster writes a new options file on startup; this one contains build paths.
"$tar" -czf "$output" --exclude './postmaster.opts' -C "$data" .
