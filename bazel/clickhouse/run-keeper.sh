#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir=$(mktemp -d "${TEST_TMPDIR:?}/clickhouse-keeper.XXXXXX")
runtime=${CLICKHOUSE_RUNTIME_DIR:-$dir}
export CLICKHOUSE_KEEPER_LOG="$runtime/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$runtime/snapshots"
ln -sfnT -- "$runtime" "$TEST_TMPDIR/clickhouse-replicas-${CLICKHOUSE_KEEPER_PORT:?}"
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
            <max_log_file_size>0</max_log_file_size>
        </coordination_settings>
        <raft_configuration>
            <server><port replace="1" from_env="CLICKHOUSE_RAFT_PORT"/></server>
        </raft_configuration>
    </keeper_server>
</clickhouse>
XML
cd "$dir"
"$runfiles/$CLICKHOUSE" keeper --config-file=keeper.xml &
keeper=$!
stop() {
  kill -KILL "$keeper" 2>/dev/null || true
  wait "$keeper" || true
}
trap 'stop; exit 143' TERM
trap 'stop; exit 130' INT
wait "$keeper"
