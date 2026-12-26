#!/usr/bin/env bash
set -euo pipefail
export TZ=UTC

(($# == 2 || $# == 4)) || {
  echo "usage: $0 <postgres binary> <output tar> [<dispatch binary> <web dist>]" >&2
  exit 2
}
pgbin=${1%/*}
output=$2
scratch=$(mktemp -d "${TMPDIR:-/tmp}/postgres-template.XXXXXX")
data="$scratch/pgdata"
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
  -o "-h '' -k '$scratch' -c shared_preload_libraries=pg_textsearch -c fsync=off -c synchronous_commit=off -c jit=off"; then
  cat "$scratch/postgres.log" >&2
  exit 1
fi
psql=("$pgbin/psql" -X -h "$scratch" -U postgres -v ON_ERROR_STOP=1)
"${psql[@]}" -d postgres -c 'create database dispatch_e2e'
"${psql[@]}" -d dispatch_e2e -c 'create extension vector'
if (($# == 4)); then
  dispatch=$(realpath "$3")
  web_dist=$(realpath "$4")
  env -i DATABASE_URL="postgresql://postgres@/dispatch_e2e?host=$scratch&sslmode=disable" \
    DISPATCH_AGENT_TOKEN=e2e-token DISPATCH_IDENTITY=header:X-Dispatch-User \
    DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1 DISPATCH_WEB_DIST="$web_dist" \
    HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent "$dispatch" migrate
fi
"$pgbin/pg_ctl" -D "$data" -m fast -w stop
tar -C "$data" --exclude=./postmaster.opts -cf "$output" .
