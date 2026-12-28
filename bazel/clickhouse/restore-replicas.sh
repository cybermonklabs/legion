#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
query() {
  "$runfiles/${CLICKHOUSE:?}" client --host 127.0.0.1 --port "$1" --user admin --password admin --query "$2"
}
"$runfiles/${CLICKHOUSE_STATE_TOOL:?}" -restore "$runfiles/${CLICKHOUSE_STATE:?}" -url "http://127.0.0.1:${CLICKHOUSE_RESTORED_HTTP_PORT:?}"
path=$(query "${CLICKHOUSE_RESTORED_NATIVE_PORT:?}" "SELECT zookeeper_path FROM system.database_replicas WHERE database = 'events'")
query "${CLICKHOUSE_JOINING_NATIVE_PORT:?}" "CREATE DATABASE events ENGINE = Replicated('$path', '{shard}', '{replica}')"
query "$CLICKHOUSE_JOINING_NATIVE_PORT" "SYSTEM SYNC DATABASE REPLICA events"
while read -r table; do
  query "$CLICKHOUSE_JOINING_NATIVE_PORT" "SYSTEM SYNC REPLICA events.\`$table\`"
done < <(query "$CLICKHOUSE_JOINING_NATIVE_PORT" "SELECT name FROM system.tables WHERE database = 'events' AND engine LIKE 'Replicated%'")
