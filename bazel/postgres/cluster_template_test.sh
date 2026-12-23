#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
psql_bin=${runfiles}/${POSTGRES%/*}/psql
metrics=${TEST_UNDECLARED_OUTPUTS_DIR:?}/services-start.jsonl
ports=("$PG_FRESH" "$PG_FRESH_BUN" "$PG_COPY" "$PG_COPY_BUN" "$PG_COPY_STAT" "$PG_MISMATCH")

sql() {
  local port=$1
  shift
  PGPASSWORD=ci PGSSLMODE=disable "$psql_bin" -X -w -qAt -v ON_ERROR_STOP=1 \
    -h 127.0.0.1 -p "$port" -U postgres -d postgres "$@"
}

assert_eq() {
  if [[ "$1" != "$2" ]]; then
    printf '%s: expected <%s>, got <%s>\n' "$3" "$2" "$1" >&2
    exit 1
  fi
}

snapshot() {
  sql "$1" <<'SQL'
SELECT name, setting FROM pg_settings WHERE name IN (
  'dynamic_shared_memory_type', 'fsync', 'full_page_writes', 'listen_addresses',
  'max_prepared_transactions', 'pg_textsearch.compress_segments', 'server_encoding',
  'synchronous_commit', 'unix_socket_directories'
) ORDER BY name COLLATE "C";
SELECT datcollate, datctype FROM pg_database WHERE datname = current_database();
SELECT collname FROM pg_collation WHERE collprovider = 'c' ORDER BY collname COLLATE "C";
SELECT string_agg(DISTINCT auth_method, ',' ORDER BY auth_method)
  FROM pg_hba_file_rules WHERE type = 'host';
SELECT string_agg(DISTINCT auth_method, ',' ORDER BY auth_method)
  FROM pg_hba_file_rules WHERE type = 'local';
SELECT name, setting FROM pg_settings WHERE name IN ('shared_buffers', 'autovacuum_worker_slots')
  ORDER BY name COLLATE "C";
SELECT datcollversion = pg_database_collation_actual_version(oid)
  FROM pg_database WHERE datname = 'template1';
SQL
}

expected_settings=$(cat <<'SETTINGS'
dynamic_shared_memory_type|mmap
fsync|off
full_page_writes|off
listen_addresses|127.0.0.1
max_prepared_transactions|10
pg_textsearch.compress_segments|off
server_encoding|UTF8
synchronous_commit|off
unix_socket_directories|
en_US.utf8|en_US.utf8
SETTINGS
)
fresh=$(snapshot "$PG_FRESH")
fresh_bun=$(snapshot "$PG_FRESH_BUN")
for settings in "$fresh" "$fresh_bun"; do
  if [[ "$settings" != "$expected_settings"$'\n'*$'\nen_US\nen_US.utf8\nscram-sha-256\ntrust\n'*$'\nt' ]]; then
    printf 'fresh cluster has unexpected settings:\n%s\n' "$settings" >&2
    exit 1
  fi
done
assert_eq "$(snapshot "$PG_COPY")" "$fresh" 'default cluster settings'
assert_eq "$(snapshot "$PG_COPY_BUN")" "$fresh_bun" 'Bun cluster settings'
assert_eq "$(snapshot "$PG_COPY_STAT")" "$fresh" 'pg_stat cluster settings'
assert_eq "$(snapshot "$PG_MISMATCH")" "$fresh_bun" 'incompatible template fallback settings'

controls=()
for port in "${ports[@]}"; do
  data_path=$(sql "$port" -c 'SHOW data_directory')
  assert_eq "$data_path" "$TEST_TMPDIR/pg-$port" "cluster directory on port $port"
  control=$data_path/global/pg_control
  if [[ ! -O "$control" || ! -w "$control" || -L "$data_path" ]]; then
    echo "port $port does not have a private writable cluster at $data_path" >&2
    exit 1
  fi
  mode=$(stat -c '%a' "$data_path")
  # A setgid parent can add its group-inheritance bit; no other user may access PGDATA.
  assert_eq "${mode: -3}" 700 "cluster directory access on port $port"
  for previous in "${controls[@]}"; do
    if [[ "$control" -ef "$previous" ]]; then
      echo "port $port shares its control file with $previous" >&2
      exit 1
    fi
  done
  controls+=("$control")

  iterations=1
  if [[ "$port" == "$PG_FRESH_BUN" || "$port" == "$PG_COPY_BUN" || "$port" == "$PG_MISMATCH" ]]; then
    iterations=4096
  fi
  assert_eq "$(sql "$port" -c "SELECT split_part(rolpassword, ':', 1) FROM pg_authid WHERE rolname = 'postgres'")" \
    "SCRAM-SHA-256\$$iterations" "stored verifier on port $port"
  if result=$(PGPASSWORD=incorrect PGSSLMODE=disable "$psql_bin" -X -w -h 127.0.0.1 \
      -p "$port" -U postgres -d postgres -c 'SELECT 1' 2>&1); then
    echo "port $port accepted the wrong password" >&2
    exit 1
  fi
  if [[ "$result" != *'password authentication failed for user "postgres"'* ]]; then
    printf 'expected a password rejection on port %s, got <%s>\n' "$port" "$result" >&2
    exit 1
  fi

  if [[ "$port" == "$PG_COPY_STAT" ]]; then
    assert_eq "$(sql "$port" -c 'SHOW max_connections')" 200 'pg_stat connections'
    assert_eq "$(sql "$port" -c 'SHOW shared_preload_libraries')" pg_stat_statements,pg_textsearch 'pg_stat preload'
    sql "$port" -c 'CREATE EXTENSION pg_stat_statements' -c 'SELECT count(*) FROM pg_stat_statements'
  else
    assert_eq "$(sql "$port" -c 'SHOW max_connections')" 1255 "connections on port $port"
    assert_eq "$(sql "$port" -c 'SHOW shared_preload_libraries')" pg_textsearch "preload on port $port"
  fi
  sql "$port" -c 'CREATE EXTENSION vector' -c 'CREATE EXTENSION pg_textsearch'
  assert_eq "$(sql "$port" -c "SELECT extname || ':' || extversion FROM pg_extension WHERE extname IN ('vector', 'pg_textsearch') ORDER BY extname COLLATE \"C\"")" \
    $'pg_textsearch:1.5.1\nvector:0.8.7' "extensions on port $port"
  assert_eq "$(sql "$port" -c "SELECT '[1,2]'::vector <-> '[1,2]'::vector")" 0 "vector distance on port $port"

  sql "$port" -c 'CREATE DATABASE template_probe'
  # Every cluster must start empty even after the test has written to the other live servers.
  assert_eq "$(sql "$port" -c "SELECT to_regclass('public.cluster_probe') IS NULL")" t "empty cluster on port $port"
  sql "$port" -c 'CREATE TABLE cluster_probe (marker int, body text)' \
    -c "INSERT INTO cluster_probe VALUES ($port, 'orrery')" \
    -c "CREATE INDEX cluster_probe_bm25 ON cluster_probe USING bm25 (body) WITH (text_config='english')"

  part=copy
  if [[ "$port" == "$PG_FRESH" || "$port" == "$PG_FRESH_BUN" || "$port" == "$PG_MISMATCH" ]]; then
    part=initdb
  fi
  actual=$(grep -F "\"server\":\"127.0.0.1:$port\"" "$metrics" | cut -d '"' -f 8)
  assert_eq "$actual" "$part"$'\nstart\nhealthy' "startup phases on port $port"
done

for port in "${ports[@]}"; do
  assert_eq "$(sql "$port" -c "SELECT marker FROM cluster_probe ORDER BY body <@> to_bm25query('orrery', 'cluster_probe_bm25') LIMIT 1")" \
    "$port" "private write on port $port"
done
