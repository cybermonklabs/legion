#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
dir="${TEST_TMPDIR:?}/clickhouse-${CLICKHOUSE_HTTP_PORT:?}"
runtime=${CLICKHOUSE_RUNTIME_DIR:-$dir}
restored="$runtime/.restored"
export CLICKHOUSE_DATA="$runtime/data/"
export CLICKHOUSE_ACCESS="$runtime/access/"
export CLICKHOUSE_KEEPER_LOG="$runtime/keeper/log"
export CLICKHOUSE_KEEPER_SNAPSHOTS="$runtime/keeper/snapshots"
export CLICKHOUSE_WATCHDOG_ENABLE=0
mkdir -p "$dir/config.d" "$dir/users.d"
if [[ -n ${CLICKHOUSE_REPLICA_STATE:-} && ! -e $CLICKHOUSE_DATA ]]; then
  cp -RL -- "$runfiles/$CLICKHOUSE_REPLICA_STATE/data" "${CLICKHOUSE_DATA%/}"
  chmod -R u+w -- "$CLICKHOUSE_DATA"
  link=$(find "$CLICKHOUSE_DATA" -type l -print -quit)
  if [[ -n $link ]]; then
    echo "ClickHouse: the copy of $CLICKHOUSE_REPLICA_STATE holds the link $link" >&2
    exit 1
  fi
  for file in uuid metadata/events.sql; do
    if [[ ! -f $CLICKHOUSE_DATA$file ]]; then
      echo "ClickHouse: the copy of $CLICKHOUSE_REPLICA_STATE has no $file, so the server would start without its events database" >&2
      exit 1
    fi
  done
fi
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
    stop_read() {
      trap '' HUP INT TERM
      if [[ -n ${!:-} ]]; then
        kill -TERM "$!" 2>/dev/null || :
        wait "$!" 2>/dev/null || :
      fi
      exit "$1"
    }
    trap 'stop_read 129' HUP
    trap 'stop_read 130' INT
    trap 'stop_read 143' TERM
    timeout -k 1s 8s bash -c '
      stop_readers() {
        trap "" TERM
        local reader
        for reader in $(jobs -p); do
          kill -KILL "$reader" 2>/dev/null || :
        done
        wait 2>/dev/null
        exit 1
      }
      trap stop_readers TERM
      bytes=$(stat -Lc %s -- "$1") || exit 1
      blocks=$(((bytes + 1048575) / 1048576))
      span=$(((blocks + 15) / 16))
      readers=()
      for ((part = 0; part < 16; part++)); do
        dd if="$1" of=/dev/null bs=1M skip=$((part * span)) count="$span" status=none &
        readers+=("$!")
      done
      status=0
      for reader in "${readers[@]}"; do
        wait "$reader" || status=1
      done
      exit "$status"
    ' bash "$runfiles/$CLICKHOUSE" &
    if ! wait "$!" 2>/dev/null; then
      (echo 'ClickHouse: could not finish reading the server program before startup' >&2) || :
    fi
    trap - HUP INT TERM
  fi
fi
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_CONFIG" "$dir/config.xml"
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_BASE_USERS" "$dir/users.xml"
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_FIXTURE_CONFIG" "$dir/config.d/legion.xml"
cp -T --remove-destination -- "$runfiles/$CLICKHOUSE_FIXTURE_USERS" "$dir/users.d/legion.xml"
hold=()
if [[ -n ${CLICKHOUSE_BACKUP_ROOT:-} ]]; then
  export CLICKHOUSE_PAUSE_VIEWS=${CLICKHOUSE_PAUSE_VIEWS:-0}
  if [[ ${CLICKHOUSE_HOLD_VIEWS:-0} == 1 ]]; then
    # Hold every refreshable view from the server's start, through each restore, until a test
    # starts it (telemetrytest.RestoreHeldFixture).
    CLICKHOUSE_PAUSE_VIEWS=1
    hold=(-hold-views)
  fi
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
if [[ -n ${CLICKHOUSE_REPLICA_STATE:-} ]]; then
  export CLICKHOUSE_NATIVE_SHUTDOWN_LOG="$dir/native-shutdown.log"
  rm -f -- "$CLICKHOUSE_NATIVE_SHUTDOWN_LOG"
  touch -- "$CLICKHOUSE_NATIVE_SHUTDOWN_LOG"
  cat > "$dir/config.d/zz-native-shutdown.xml" <<'XML'
<clickhouse>
    <logger>
        <log from_env="CLICKHOUSE_NATIVE_SHUTDOWN_LOG"/>
        <console_log_level>warning</console_log_level>
        <shutdown_level>information</shutdown_level>
    </logger>
</clickhouse>
XML
fi
cd "$dir"
if [[ -z $restore ]]; then
  exec "$runfiles/$CLICKHOUSE" server --config-file=config.xml
fi
"$runfiles/$CLICKHOUSE" server --config-file=config.xml &
server=$!
restorer=
stop() {
  if [[ -n $restorer ]]; then
    kill "$restorer" 2>/dev/null || true
    wait "$restorer" || true
  fi
  kill -KILL "$server" 2>/dev/null || true
  wait "$server" || true
}
trap 'stop; exit 143' TERM
trap 'stop; exit 130' INT
"$runfiles/$CLICKHOUSE_STATE_TOOL" -restore "$CLICKHOUSE_BACKUP_ROOT" "${hold[@]}" -url "http://127.0.0.1:$CLICKHOUSE_HTTP_PORT" &
restorer=$!
status=0
wait "$restorer" || status=$?
restorer=
if ((status != 0)) || ! touch "$restored"; then
  stop
  exit 1
fi
wait "$server"
