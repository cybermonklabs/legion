#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir="${TEST_TMPDIR:?}/clickhouse-${CLICKHOUSE_HTTP_PORT:?}"
if [[ -n ${CLICKHOUSE_STATE:-} && -z $LEGION_REPLICA ]]; then
  dir=$(mktemp -d "$dir.XXXXXX")
fi
export CLICKHOUSE_DATA="$dir/data/"
export CLICKHOUSE_ACCESS="$dir/access/"
export CLICKHOUSE_KEEPER_LOG="$dir/keeper/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$dir/keeper/snapshots"
mkdir -p "$dir/config.d" "$dir/users.d"
if [[ -n ${CLICKHOUSE_STATE:-} && -z $LEGION_REPLICA ]]; then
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
cd "$dir"
exec "$runfiles/$CLICKHOUSE" server --config-file=config.xml
