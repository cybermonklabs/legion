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

checkpoint_leases=${CLICKHOUSE_CHECKPOINT_LEASES:-}
if [[ -n $checkpoint_leases ]]; then
  [[ "$runtime" == "$dir" && -n ${CLICKHOUSE_BACKUP_ROOT:-} && -z $LEGION_REPLICA ]]
  generation_file="$dir/.lease-generation"
  stopped_file="$dir/.lease-stopped"
  checkpoint="$dir/pristine"
  generation=0
  if [[ -z $restore ]]; then
    generation=$(<"$generation_file")
    [[ $generation =~ ^(0|[1-9][0-9]*)$ && $(<"$stopped_file") == "$generation" ]]
    state=(data access keeper)
    # The active paths stay fixed because ClickHouse metadata can refer to them.
    if [[ $generation == 0 ]]; then
      mkdir "$checkpoint"
      for entry in "${state[@]}"; do
        cp -a --reflink=auto -- "$runtime/$entry" "$checkpoint/"
      done
    else
      for entry in "${state[@]}"; do
        rm -rf -- "$runtime/$entry"
        cp -a --reflink=auto -- "$checkpoint/$entry" "$runtime/"
      done
    fi
    generation=$((generation + 1))
  fi
  rm -f -- "$stopped_file"
  printf '%s\n' "$generation" > "$generation_file"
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
if [[ -z $restore && -z $checkpoint_leases ]]; then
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
  kill "$server" 2>/dev/null || true
  wait "$server" || true
}
stop_lease() {
  if [[ -n $restorer || ! -f "$restored" ]]; then
    stop
    exit 143
  fi
  kill -TERM "$server" 2>/dev/null || true
  wait "$server" || exit 1
  printf '%s\n' "$generation" > "$stopped_file"
  exit 0
}
if [[ -n $checkpoint_leases ]]; then
  trap stop_lease TERM
else
  trap 'stop; exit 143' TERM
fi
trap 'stop; exit 130' INT
if [[ -n $restore ]]; then
  "$runfiles/$CLICKHOUSE_STATE_TOOL" -restore "$CLICKHOUSE_BACKUP_ROOT" -url "http://127.0.0.1:$CLICKHOUSE_HTTP_PORT" &
  restorer=$!
  status=0
  wait "$restorer" || status=$?
  restorer=
  if ((status != 0)) || ! touch "$restored"; then
    stop
    exit 1
  fi
fi
wait "$server"
