#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir=$(mktemp -d "${TEST_TMPDIR:?}/clickhouse-keeper.XXXXXX")
export CLICKHOUSE_KEEPER_LOG="$dir/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$dir/snapshots"
if [[ -n ${KEEPER_STATE:-} ]]; then
  cp -R -- "$runfiles/$KEEPER_STATE/snapshots" "$CLICKHOUSE_KEEPER_SNAPSHOTS"
  cp -- "$runfiles/$KEEPER_STATE/state" "$dir/state"
  chmod -R u+w -- "$CLICKHOUSE_KEEPER_SNAPSHOTS" "$dir/state"
fi
mkdir "$dir/conf.d"
cp "$runfiles/$KEEPER_CONFIG" "$dir/keeper.xml"
cat > "$dir/conf.d/zz-service.xml" <<'XML'
<clickhouse>
    <listen_host replace="1">127.0.0.1</listen_host>
    <interserver_listen_host>127.0.0.1</interserver_listen_host>
    <keeper_server>
        <tcp_port replace="1" from_env="CLICKHOUSE_KEEPER_PORT"/>
        <log_storage_path replace="1" from_env="CLICKHOUSE_KEEPER_LOG"/>
        <snapshot_storage_path replace="1" from_env="CLICKHOUSE_KEEPER_SNAPSHOTS"/>
        <coordination_settings>
            <min_time_between_fsyncs_ms>0</min_time_between_fsyncs_ms>
            <force_sync>false</force_sync>
        </coordination_settings>
        <raft_configuration>
            <server><port replace="1" from_env="CLICKHOUSE_RAFT_PORT"/></server>
        </raft_configuration>
    </keeper_server>
</clickhouse>
XML
cd "$dir"
exec "$runfiles/$CLICKHOUSE" keeper --config-file=keeper.xml
