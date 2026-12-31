#!/usr/bin/env bash
set -euo pipefail
export TZ=UTC

pgbin=${1%/*}
dispatch=$(realpath "$2")
web_dist=$(realpath "$3")
output=$4
scratch=$(mktemp -d "${TMPDIR:-/tmp}/layout-pg.XXXXXX")
data="$scratch/pgdata"
cleanup() {
  if "$pgbin/pg_ctl" -D "$data" status >/dev/null 2>&1; then
    "$pgbin/pg_ctl" -D "$data" -m fast -w stop >&2
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

built_from=$(date -u +%Y-%m-%dT%H:%M:%S.%6NZ)

"$pgbin/initdb" -D "$data" -U postgres --auth=trust --no-sync --wal-segsize=1 -E UTF8 --locale=C.UTF-8
if ! "$pgbin/pg_ctl" -D "$data" -l "$scratch/postgres.log" -w start \
  -o "-h '' -k '$scratch' -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off -c fsync=off -c synchronous_commit=off -c jit=off"; then
  cat "$scratch/postgres.log" >&2
  exit 1
fi
psql=("$pgbin/psql" -X -h "$scratch" -U postgres -v ON_ERROR_STOP=1)
"${psql[@]}" -d postgres -c 'create database dispatch_e2e'
"${psql[@]}" -d dispatch_e2e -c 'create extension vector'
env -i DATABASE_URL="postgresql://postgres@/dispatch_e2e?host=$scratch&sslmode=disable" \
  DISPATCH_AGENT_TOKEN=e2e-token DISPATCH_IDENTITY=header:X-Dispatch-User \
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1 DISPATCH_WEB_DIST="$web_dist" \
  HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent "$dispatch" migrate
self_dated=$("${psql[@]}" -At -d dispatch_e2e -c "select count(*) from public.archive_clock_migration_probe, public.schema_migrations where recorded_at = timestamptz '2026-12-31 19:05:58+00' and version = 20261231190558")
if [[ "$self_dated" != 1 ]]; then
  echo 'archive clock probe did not find its applied self-dating migration' >&2
  exit 1
fi
"${psql[@]}" -d postgres -c 'create database dispatch_e2e_migrated template dispatch_e2e allow_connections false'
"$pgbin/pg_ctl" -D "$data" -m fast -w stop
printf '%s\n%s\n' "$built_from" "$(date -u +%Y-%m-%dT%H:%M:%S.%6NZ)" \
  >"$data/dispatch-e2e-archive-clock"
tar -C "$data" --exclude=./postmaster.opts -cf "$output" .
