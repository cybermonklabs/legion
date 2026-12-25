#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir="${TEST_TMPDIR:?}/clickhouse-${CLICKHOUSE_HTTP_PORT:?}"
export CLICKHOUSE_DATA="$dir/data/"
export CLICKHOUSE_ACCESS="$dir/access/"
export CLICKHOUSE_KEEPER_LOG="$dir/keeper/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$dir/keeper/snapshots"
mkdir -p "$dir/config.d" "$dir/users.d"
if [[ -n ${CLICKHOUSE_STATE:-} ]]; then
  cp -RL "$runfiles/$CLICKHOUSE_STATE/." "$dir/"
  chmod -R u+w "$dir"
fi
cp "$runfiles/$CLICKHOUSE_CONFIG" "$dir/config.xml"
cp "$runfiles/$CLICKHOUSE_BASE_USERS" "$dir/users.xml"
cp "$runfiles/$CLICKHOUSE_FIXTURE_CONFIG" "$dir/config.d/legion.xml"
cp "$runfiles/$CLICKHOUSE_FIXTURE_USERS" "$dir/users.d/legion.xml"
if [[ -n $LEGION_REPLICA ]]; then
  cp "$runfiles/$CLICKHOUSE_FIXTURE_REPLICA" "$dir/config.d/replica.xml"
  cat > "$dir/config.d/zz-service.xml" <<'XML'
<clickhouse>
    <interserver_http_host replace="1">127.0.0.1</interserver_http_host>
    <zookeeper>
        <node>
            <host replace="1">127.0.0.1</host>
            <port replace="1" from_env="CLICKHOUSE_KEEPER_PORT"/>
        </node>
    </zookeeper>
</clickhouse>
XML
else
  cat > "$dir/config.d/zz-service.xml" <<'XML'
<clickhouse>
    <max_server_memory_usage replace="1" from_env="CLICKHOUSE_MEMORY"/>
    <user_directories>
        <users_xml><path>users.xml</path></users_xml>
        <local_directory><path from_env="CLICKHOUSE_ACCESS"/></local_directory>
    </user_directories>
    <keeper_server>
        <tcp_port replace="1" from_env="CLICKHOUSE_KEEPER_PORT"/>
        <log_storage_path replace="1" from_env="CLICKHOUSE_KEEPER_LOG"/>
        <snapshot_storage_path replace="1" from_env="CLICKHOUSE_KEEPER_SNAPSHOTS"/>
        <coordination_settings>
            <force_sync>false</force_sync>
        </coordination_settings>
        <raft_configuration>
            <server><port replace="1" from_env="CLICKHOUSE_RAFT_PORT"/></server>
        </raft_configuration>
    </keeper_server>
    <zookeeper>
        <node><port replace="1" from_env="CLICKHOUSE_KEEPER_PORT"/></node>
    </zookeeper>
</clickhouse>
XML
fi
if [[ -n ${CLICKHOUSE_STATE:-} || ${CLICKHOUSE_COMPACT_PROBES:-} == 1 ]]; then
  command -v awk >/dev/null
  exec 2> >(awk '
    skipping && (/^[[:space:]]*$/ || /^[0-9]+\.[[:space:]]/ || /^Job.s origin stack trace:/ || /^ \(version /) { next }
    { skipping = 0 }
    /<Error> executeQuery: Code: (159|529)\./ &&
      (/\(in query: SYSTEM SYNC DATABASE REPLICA events\)/ ||
       /\(in query: CREATE TABLE IF NOT EXISTS events\.legion_schema_versions \(version UInt64\) ENGINE = ReplicatedReplacingMergeTree ORDER BY version\)/) &&
      match($0, /\{[^}]+\}/) {
        probe[substr($0, RSTART, RLENGTH)] = 1
        match($0, /Code: (159|529)\./)
        print substr($0, 1, index($0, " <Error>")) "<Information> Readiness probe: " substr($0, RSTART, RLENGTH)
        fflush()
        skipping = index($0, "Stack trace (") > 0
        next
      }
    /<Error> DynamicQueryHandler: Code: (159|529)\./ && match($0, /\{[^}]+\}/) && (substr($0, RSTART, RLENGTH) in probe) {
      delete probe[substr($0, RSTART, RLENGTH)]
      skipping = index($0, "Stack trace (") > 0
      next
    }
    { print; fflush() }
  ' >&2)
fi
cd "$dir"
exec "$runfiles/$CLICKHOUSE" server --config-file=config.xml
