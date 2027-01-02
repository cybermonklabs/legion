#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C TZ=UTC

pgbin=$(dirname "$1")
template_key() {
  # Relative names keep the key the same in each Bazel execution root.
  printf '%s\n' "$1"
  sha256sum < "$pgbin/postgres"
  "$pgbin/postgres" --version
  printf '%s\n' 'shutdown=shut down'
  sha256sum < "$0"
  sha256sum < "$2"
  (cd "$pgbin/.." && find -L . -type f -print0 | sort -z | xargs -0 sha256sum) | sha256sum
}

case "$2" in
key) template_key "$3" "$4"; exit ;;
build) ;;
*) echo "build-cross-build-postgres: expected key or build, got $2" >&2; exit 2 ;;
esac
release=$(realpath "$3")
key=$4
held_port=$5
output=$6
digest=$7
commit=$(<"$release/COMMIT")
if [[ ! $commit =~ ^[0-9a-f]{40}$ ]]; then
  echo "build-cross-build-postgres: invalid earlier release commit $commit" >&2
  exit 1
fi

scratch=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-pg-b.XXXXXXXX")
data=$scratch/pgdata
pid=
stop_dispatch() {
  local end=$((SECONDS + 15)) status=0
  kill -TERM "$pid" 2>/dev/null || true
  while kill -0 "$pid" 2>/dev/null; do
    if ((SECONDS >= end)); then
      echo "build-cross-build-postgres: Dispatch B ($commit) would not stop" >&2
      kill -KILL "$pid" 2>/dev/null || true
      status=1
      break
    fi
    sleep 0.1
  done
  wait "$pid" || status=1
  pid=
  return "$status"
}
cleanup() {
  local status=$?
  if [[ -n $pid ]]; then
    stop_dispatch || true
  fi
  if ((status != 0)); then
    for log in "$scratch"/*.log; do
      [[ ! -f $log ]] || cat "$log" >&2
    done
  fi
  if "$pgbin/pg_ctl" -D "$data" status >/dev/null 2>&1; then
    "$pgbin/pg_ctl" -D "$data" -m immediate -w stop >&2
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

template_key "$commit" "$held_port" > "$scratch/expected.key"
if ! cmp -s "$scratch/expected.key" "$key"; then
  echo "build-cross-build-postgres: key does not match Dispatch B ($commit) and PostgreSQL inputs" >&2
  exit 1
fi

"$pgbin/initdb" -D "$data" -U postgres --auth=trust --no-sync -E UTF8 --locale=C.UTF-8
"$pgbin/pg_ctl" -D "$data" -l "$scratch/postgres.log" -w start \
  -o "-h '' -k '$scratch' -c shared_preload_libraries=pg_textsearch -c fsync=off -c synchronous_commit=off -c jit=off"
psql=("$pgbin/psql" -XAt -h "$scratch" -U postgres -v ON_ERROR_STOP=1)
"${psql[@]}" -d postgres -c 'create database dispatch_e2e'
"${psql[@]}" -d dispatch_e2e -c 'create extension vector'

settings=(HOME="$scratch" XDG_CONFIG_HOME="$scratch" XDG_DATA_HOME="$scratch"
  LC_ALL=C TZ=UTC DATABASE_URL="postgresql://postgres@/dispatch_e2e?host=$scratch&sslmode=disable"
  DISPATCH_AGENT_TOKEN=e2e-token DISPATCH_IDENTITY=header:X-Dispatch-User
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1 DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_WEB_DIST="$release/web")

if grep -qaF 20261229080302_key_fill_control "$release/envoy-dispatch"; then
  env -i "${settings[@]}" "$release/envoy-dispatch" migrate >"$scratch/migrate.log" 2>&1
  "${psql[@]}" -d dispatch_e2e -c 'update key_fill_control set paused = true'
fi

# The release's ordinary boot migrates its own schema, including on pins without `migrate`.
env -i "${settings[@]}" "$(command -v python3)" -IS "$held_port" exec \
  --port-file "$scratch/dispatch.port" --fd-env DISPATCH_LISTEN_FD \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
  -- "$release/envoy-dispatch" >"$scratch/dispatch.log" 2>&1 &
pid=$!
end=$((SECONDS + 120))
until [[ -s $scratch/dispatch.port ]] && \
  curl --noproxy '*' -fsS --max-time 1 "http://127.0.0.1:$(<"$scratch/dispatch.port")/healthz" >/dev/null 2>&1; do
  if ! kill -0 "$pid" 2>/dev/null || ((SECONDS >= end)); then
    echo "build-cross-build-postgres: Dispatch B ($commit) did not become healthy" >&2
    exit 1
  fi
  sleep 0.2
done
schema=$("${psql[@]}" -d dispatch_e2e -c 'select max(version) from schema_migrations')
if [[ ! $schema =~ ^[1-9][0-9]*$ ]]; then
  echo "build-cross-build-postgres: Dispatch B ($commit) did not install a schema" >&2
  exit 1
fi
stop_dispatch
if [[ $("${psql[@]}" -d dispatch_e2e -c 'select count(*) from server_processes') != 0 ]]; then
  echo "build-cross-build-postgres: Dispatch B left a process registration behind" >&2
  exit 1
fi
"$pgbin/pg_ctl" -D "$data" -m fast -w stop
cp -- "$key" "$data/dispatch-e2e-template-key"
tar -C "$data" --exclude=./postmaster.opts -czf "$output" .
sha256sum < "$output" > "$digest"
printf 'Prepared PostgreSQL for Dispatch B %s at schema %s and stopped both servers\n' "$commit" "$schema"
