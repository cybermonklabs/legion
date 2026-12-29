#!/usr/bin/env bash
set -euo pipefail
export TZ=UTC

usage() {
  echo 'usage: build-layout-postgres.sh layout POSTGRES OUTPUT DISPATCH WEB_DIST | two-builds POSTGRES OUTPUT' >&2
  exit 2
}

case "${1:-}" in
  layout) [[ $# == 5 ]] || usage ;;
  two-builds) [[ $# == 3 ]] || usage ;;
  *) usage ;;
esac

mode=$1
pgbin=${2%/*}
output=$3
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

# Every time this build stores lies between these two readings of the clock. The harness moves
# the values inside that window to the restoring run's clock, so a cluster restored from a cached
# archive answers Dispatch as a fresh one does (e2e/harness-postgres.ts, rebaseArchiveClock).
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
if [[ $mode == layout ]]; then
  dispatch=$(realpath "$4")
  web_dist=$(realpath "$5")
  env -i DATABASE_URL="postgresql://postgres@/dispatch_e2e?host=$scratch&sslmode=disable" \
    DISPATCH_AGENT_TOKEN=e2e-token DISPATCH_IDENTITY=header:X-Dispatch-User \
    DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1 DISPATCH_WEB_DIST="$web_dist" \
    HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent "$dispatch" migrate
  "${psql[@]}" -d postgres -c 'create database dispatch_e2e_migrated template dispatch_e2e allow_connections false'
fi
"$pgbin/pg_ctl" -D "$data" -m fast -w stop
printf '%s\n%s\n' "$built_from" "$(date -u +%Y-%m-%dT%H:%M:%S.%6NZ)" \
  >"$data/dispatch-e2e-archive-clock"
tar -C "$data" --exclude=./postmaster.opts -cf "$output" .
