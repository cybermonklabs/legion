#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir=$(mktemp -d "${TEST_TMPDIR:?}/clickhouse-keeper.XXXXXX")
export CLICKHOUSE_KEEPER_LOG="$dir/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$dir/snapshots"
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
(
  most=0
  while sleep 1 && kill -0 $$ 2>/dev/null; do
    total=0 parts=
    for d in "$TEST_TMPDIR"/clickhouse-*; do
      kib=$(du -sk -- "$d" 2>/dev/null | cut -f1) || true
      total=$((total + ${kib:-0})) parts="$parts ${d##*/}=${kib:-0}"
    done
    if ((total > most)); then most=$total; echo "ROOM3 total=$total$parts" >&2; fi
  done
) &
exec "$runfiles/$CLICKHOUSE" keeper --config-file=keeper.xml
