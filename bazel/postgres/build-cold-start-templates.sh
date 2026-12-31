#!/usr/bin/env bash
set -euo pipefail

if (($# != 5)); then
  echo 'usage: build-cold-start-templates.sh SOCKET_OR_CLOCK BUILDTEMPLATE POSTGRES SEED DROP_SQL' >&2
  exit 2
fi
socket=$1 buildtemplate=$2 postgres=$3 seed=$4 drop_sql=$5
if [[ $socket == clock ]]; then
  exec "$buildtemplate" clock
fi

"$buildtemplate" "$socket"
pgbin=$(dirname -- "$postgres")
psql=("$pgbin/psql" -X -v ON_ERROR_STOP=1 -h "$socket" -p 5432 -U postgres)
template=$("${psql[@]}" -d postgres -Atc "
  select datname from pg_database
  where starts_with(datname, 'dispatch_shared_') and not datallowconn
    and shobj_description(oid, 'pg_database') is not null")
if [[ ! $template =~ ^dispatch_shared_[a-z0-9_]+$ ]]; then
  echo 'expected one migrated Dispatch template' >&2
  exit 1
fi

for variant in kept dropped; do
  database=dispatch_cold_start_$variant
  "${psql[@]}" -d postgres -c "create database $database template $template strategy file_copy"
  "${psql[@]}" -d postgres -c "alter database $database set jit = off"
  if [[ $variant == dropped ]]; then
    "${psql[@]}" -d "$database" -f "$drop_sql"
  fi
  "$seed" --no-migrate --scale 0.0002 --database-url "postgres://postgres@127.0.0.1:5432/$database?host=$socket&sslmode=disable"
  "${psql[@]}" -d postgres -c "alter database $database allow_connections false"
done
