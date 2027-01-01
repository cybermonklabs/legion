#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir=$(mktemp -d "${TEST_TMPDIR:?}/clickhouse-keeper.XXXXXX")
export CLICKHOUSE_KEEPER_LOG="$dir/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$dir/snapshots"
if [[ -n ${KEEPER_STATE:-} ]]; then
  # Bazel's sandbox can give each file of the state as a link: -L copies the file that each link names.
  cp -RL -- "$runfiles/$KEEPER_STATE/snapshots" "$CLICKHOUSE_KEEPER_SNAPSHOTS"
  cp -L -- "$runfiles/$KEEPER_STATE/state" "$dir/state"
  chmod -R u+w -- "$CLICKHOUSE_KEEPER_SNAPSHOTS" "$dir/state"
  link=$(find "$CLICKHOUSE_KEEPER_SNAPSHOTS" "$dir/state" -type l -print -quit)
  snapshots=("$CLICKHOUSE_KEEPER_SNAPSHOTS"/snapshot_*)
  if [[ -n $link ]]; then
    echo "Keeper: the copy of $KEEPER_STATE holds the link $link" >&2
    exit 1
  fi
  if [[ ! -f ${snapshots[0]} ]]; then
    echo "Keeper: the copy of $KEEPER_STATE has no snapshot_* file, so Keeper would start without the replicas' metadata" >&2
    exit 1
  fi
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
