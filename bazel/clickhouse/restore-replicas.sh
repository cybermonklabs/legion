#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
clickhouse="$runfiles/${CLICKHOUSE:?}"
query() {
  "$clickhouse" client --host 127.0.0.1 --port "$1" --user admin --password admin --query "$2"
}
schema=()
for file in ${CLICKHOUSE_SCHEMA:?}; do
  if [[ $file == *.up.sql ]]; then
    schema+=("$runfiles/$file")
  fi
done
sorted=$(printf '%s\n' "${schema[@]}" | LC_ALL=C sort)
mapfile -t schema <<<"$sorted"
statements=$(cat "${schema[@]}" | "$clickhouse" format -n --oneline)
synced=legion_schema_versions
while read -r statement; do
  if [[ $statement =~ ^CREATE\ TABLE\ (IF\ NOT\ EXISTS\ )?events\.([A-Za-z0-9_]+)\ .*\ SETTINGS\ .*fsync_after_insert\ =\ 1 ]]; then
    synced+=$'\n'"${BASH_REMATCH[2]}"
  fi
done <<<"$statements"
synced=$(LC_ALL=C sort -u <<<"$synced")

began=$(query "${CLICKHOUSE_RESTORED_NATIVE_PORT:?}" "SELECT toString(now64(3, 'UTC'))")
"$runfiles/${CLICKHOUSE_STATE_TOOL:?}" -restore "$runfiles/${CLICKHOUSE_STATE:?}" -url "http://127.0.0.1:${CLICKHOUSE_RESTORED_HTTP_PORT:?}"
while read -r table; do
  query "${CLICKHOUSE_RESTORED_NATIVE_PORT:?}" "ALTER TABLE events.\`$table\` MODIFY SETTING fsync_after_insert = 1, fsync_part_directory = 1"
done <<<"$synced"
path=$(query "$CLICKHOUSE_RESTORED_NATIVE_PORT" "SELECT zookeeper_path FROM system.database_replicas WHERE database = 'events'")
query "${CLICKHOUSE_JOINING_NATIVE_PORT:?}" "CREATE DATABASE events ENGINE = Replicated('$path', '{shard}', '{replica}')"
query "$CLICKHOUSE_JOINING_NATIVE_PORT" "SYSTEM SYNC DATABASE REPLICA events"
tables=$(query "$CLICKHOUSE_JOINING_NATIVE_PORT" "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE 'Replicated%'")
while read -r table; do
  query "$CLICKHOUSE_JOINING_NATIVE_PORT" "SYSTEM SYNC REPLICA events.\`$table\`"
done <<<"$tables"
for port in "$CLICKHOUSE_RESTORED_NATIVE_PORT" "$CLICKHOUSE_JOINING_NATIVE_PORT"; do
  found=$(query "$port" "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' AND match(create_table_query, 'fsync_after_insert = 1') AND match(create_table_query, 'fsync_part_directory = 1') ORDER BY name")
  found=$(LC_ALL=C sort -u <<<"$found")
  if [[ $found != "$synced" ]]; then
    echo "the restored store's tables that sync each insert differ from the migrations' on port $port:" >&2
    diff <(echo "$synced") <(echo "$found") >&2 || true
    exit 1
  fi
done
starts=()
for port in "$CLICKHOUSE_RESTORED_NATIVE_PORT" "$CLICKHOUSE_JOINING_NATIVE_PORT"; do
  start=$(query "$port" "SELECT (SELECT count() FROM events.legion_schema_versions FINAL) AS migrations, (SELECT cityHash64(groupArray((version, name, checksum, applied_checksum))) FROM (SELECT version, name, checksum, applied_checksum FROM events.legion_schema_versions FINAL ORDER BY version)) AS ledger, (SELECT cityHash64(groupArray((name, create_table_query))) FROM (SELECT name, create_table_query FROM system.tables WHERE database = 'events' ORDER BY name)) AS tables, (SELECT count() FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' AND match(create_table_query, 'fsync_after_insert = 1') AND match(create_table_query, 'fsync_part_directory = 1')) AS synced_tables FORMAT TSKV")
  echo "the replica at native port $port starts with: $start"
  starts+=("$start")
done
if [[ ${starts[0]} != "${starts[1]}" ]]; then
  echo "the two replicas start apart" >&2
  exit 1
fi
for port in "$CLICKHOUSE_RESTORED_NATIVE_PORT" "$CLICKHOUSE_JOINING_NATIVE_PORT"; do
  refreshed=$(query "$port" "SELECT DISTINCT extract(create_table_query, 'APPEND TO events.([A-Za-z0-9_]+)') FROM system.tables WHERE database = 'events' AND engine = 'MaterializedView' AND match(create_table_query, 'REFRESH EVERY') ORDER BY 1")
  rowed=$(query "$port" "SELECT DISTINCT table FROM system.parts WHERE database = 'events' AND active AND rows > 0 AND table != 'legion_schema_versions' ORDER BY table")
  while read -r table; do
    if [[ -z $table ]]; then
      continue
    fi
    if ! grep -Fqx -- "$table" <<<"$refreshed"; then
      echo "the restored store's events.$table holds rows on port $port, and no refresh appends to it:" >&2
      query "$port" "SELECT * FROM events.\`$table\` LIMIT 5 FORMAT TSV" >&2
      exit 1
    fi
    stray=$(query "$port" "SELECT count() FROM events.\`$table\` WHERE NOT (snapshot_rows = 1 AND toString(project) = '' AND toString(issue_key) = '' AND snapshot_at >= toDateTime64('$began', 3, 'UTC')) SETTINGS apply_deleted_mask = 0, optimize_use_projections = 0")
    if [[ $stray != 0 ]]; then
      echo "the restored store's events.$table holds $stray rows on port $port that are not an empty snapshot a refresh wrote after the restore began at $began" >&2
      exit 1
    fi
  done <<<"$rowed"
  echo "the replica at native port $port holds outside the ledger only empty refresh snapshots written after the restore began at $began, in: ${rowed//$'\n'/ }"
done
