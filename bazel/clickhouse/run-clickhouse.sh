#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir=$(mktemp -d "${TEST_TMPDIR:?}/clickhouse.XXXXXX")
export CLICKHOUSE_DATA="$dir/data/"
export CLICKHOUSE_KEEPER_LOG="$dir/keeper/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$dir/keeper/snapshots"
mkdir "$dir/config.d"
cp "$runfiles/$CLICKHOUSE_CONFIG" "$dir/config.xml"
cp "$runfiles/$CLICKHOUSE_FIXTURE_CONFIG" "$dir/config.d/legion.xml"
cp "$runfiles/$CLICKHOUSE_FIXTURE_USERS" "$dir/users.xml"
cat > "$dir/config.d/zz-service.xml" <<'XML'
<clickhouse>
    <max_server_memory_usage replace="1" from_env="CLICKHOUSE_MEMORY"/>
    <keeper_server>
        <tcp_port replace="1" from_env="CLICKHOUSE_KEEPER_PORT"/>
        <log_storage_path replace="1" from_env="CLICKHOUSE_KEEPER_LOG"/>
        <snapshot_storage_path replace="1" from_env="CLICKHOUSE_KEEPER_SNAPSHOTS"/>
        <raft_configuration>
            <server><port replace="1" from_env="CLICKHOUSE_RAFT_PORT"/></server>
        </raft_configuration>
    </keeper_server>
    <zookeeper>
        <node><port replace="1" from_env="CLICKHOUSE_KEEPER_PORT"/></node>
    </zookeeper>
</clickhouse>
XML
cd "$dir"
exec "$runfiles/$CLICKHOUSE" server --config-file=config.xml
