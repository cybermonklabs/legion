#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir="${TEST_TMPDIR:?}/clickhouse-${CLICKHOUSE_HTTP_PORT:?}"
runtime=${CLICKHOUSE_RUNTIME_DIR:-$dir}
if [[ -n $LEGION_REPLICA ]]; then
  runtime="$(readlink -ev -- "$TEST_TMPDIR/clickhouse-replicas-${CLICKHOUSE_KEEPER_PORT:?}")/$LEGION_REPLICA"
  mkdir -p -- "$runtime"
fi
restored="$runtime/.restored"
export CLICKHOUSE_DATA="$runtime/data/"
export CLICKHOUSE_ACCESS="$runtime/access/"
export CLICKHOUSE_KEEPER_LOG="$runtime/keeper/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$runtime/keeper/snapshots"
export CLICKHOUSE_WATCHDOG_ENABLE=0
mkdir -p "$dir/config.d" "$dir/users.d"
restore=
if [[ -n ${CLICKHOUSE_STATE:-} ]]; then
  export CLICKHOUSE_BACKUP_ROOT="$runfiles/$CLICKHOUSE_STATE"
  if [[ "$runtime" != "$dir" ]]; then
    ln -sfnT -- "$restored" "$dir/.restored"
  elif [[ -L "$restored" ]]; then
    rm -- "$restored"
  fi
  if [[ ! -f "$restored" ]]; then
    restore=1
  fi
fi
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_CONFIG" "$dir/config.xml"
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_BASE_USERS" "$dir/users.xml"
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_FIXTURE_CONFIG" "$dir/config.d/legion.xml"
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_FIXTURE_USERS" "$dir/users.d/legion.xml"
if [[ -n ${CLICKHOUSE_BACKUP_ROOT:-} ]]; then
  export CLICKHOUSE_PAUSE_VIEWS=${CLICKHOUSE_PAUSE_VIEWS:-0}
  cat > "$dir/config.d/fixture-backup.xml" <<'XML'
<clickhouse>
    <backups><allowed_path from_env="CLICKHOUSE_BACKUP_ROOT"/></backups>
</clickhouse>
XML
  cat > "$dir/users.d/fixture-backup.xml" <<'XML'
<clickhouse>
    <profiles>
        <default><stop_refreshable_materialized_views_on_startup from_env="CLICKHOUSE_PAUSE_VIEWS"/></default>
    </profiles>
</clickhouse>
XML
fi
if [[ -n $LEGION_REPLICA ]]; then
  cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_FIXTURE_REPLICA" "$dir/config.d/replica.xml"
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
            <min_time_between_fsyncs_ms>0</min_time_between_fsyncs_ms>
            <force_sync>false</force_sync>
            <max_log_file_size>0</max_log_file_size>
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
stop() {
  # shellcheck disable=SC2046
  kill -KILL $(jobs -p) 2>/dev/null || true
  wait
}
trap 'stop; exit 143' TERM
trap 'stop; exit 130' INT
program="$runfiles/$CLICKHOUSE"
if size=$(stat -L -c %s -- "$program"); then
  part=$((size / 16777216 + 1))
  for ((at = 0; at << 20 < size; at += part)); do
    setpriv --pdeathsig KILL dd if="$program" of=/dev/null bs=1M skip="$at" count="$part" status=none &
  done
  wait
fi
if [[ -z $restore && -z ${CLICKHOUSE_SHM_MIB:-} ]]; then
  exec "$program" server --config-file=config.xml
fi
"$program" server --config-file=config.xml &
server=$!
if [[ -n $restore ]]; then
  "$runfiles/$CLICKHOUSE_STATE_TOOL" -restore "$CLICKHOUSE_BACKUP_ROOT" -url "http://127.0.0.1:$CLICKHOUSE_HTTP_PORT" &
  status=0
  wait "$!" || status=$?
  if ((status != 0)) || ! touch "$restored"; then
    stop
    exit 1
  fi
fi
wait "$server"
