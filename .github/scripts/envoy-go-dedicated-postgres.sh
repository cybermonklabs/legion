#!/usr/bin/env bash
# Start and probe the Postgres servers used by envoy-go's unit legs.
# why: .github/ci-notes/ci.md#why-six-of-leg-3s-packages-run-on-servers-of-their-own
#
#   envoy-go-dedicated-postgres.sh start <default container>
#   envoy-go-dedicated-postgres.sh probe <leg> <default container>
#
# start is for leg 3 only. probe measures the default service in every leg and the
# dedicated ones in leg 3. Exit 2 on incorrect usage; other failures are nonzero.
set -euo pipefail

usage() {
  echo 'usage: envoy-go-dedicated-postgres.sh start <default container> | probe <leg> <default container>' >&2
  exit 2
}

case ${1:-} in
  start) [[ $# == 2 && -n $2 ]] || usage ;;
  probe) [[ $# == 3 && $2 =~ ^[1-5]$ && -n $3 ]] || usage ;;
  *) usage ;;
esac

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
if [[ $1 == probe && $2 != 3 ]]; then
  exec bash "$scripts/postgres-roundtrips.sh" start "postgres=$3:5432"
fi

servers=$(python3 "$scripts/go_legs.py" --dedicated-postgres)
containers=() ports=() invocations=()
while IFS=$'\t' read -r package slug port; do
  [[ -n $package ]] || continue
  containers+=("pg-$slug")
  ports+=("$port")
  invocations+=(--invocation "database-skips-$slug=pg-$slug")
done <<< "$servers"

if [[ $1 == probe ]]; then
  services=("postgres=$3:5432")
  for i in "${!containers[@]}"; do
    services+=("${containers[i]}=${containers[i]}:${ports[i]}")
  done
  exec bash "$scripts/postgres-roundtrips.sh" start "${invocations[@]}" "${services[@]}"
fi

image=$(docker inspect --format '{{.Config.Image}}' "$2")
settings=$(bash "$scripts/postgres-service-settings.sh" --command)
read -r -a command <<< "$settings"
# Start all containers before waiting so their entrypoints initialize at the same time.
for container in "${containers[@]}"; do
  docker run --rm -d --name "$container" --shm-size=1g -e POSTGRES_PASSWORD=ci "$image" "${command[@]}"
done
for i in "${!containers[@]}"; do
  container=${containers[i]}
  for ((attempt = 1; ; attempt++)); do
    # TCP sees the final server, not the entrypoint's temporary Unix-socket server.
    if docker exec "$container" pg_isready -q -U postgres -h 127.0.0.1; then break; fi
    if (( attempt == 60 )); then
      printf '::error::%s did not accept TCP connections\n' "$container" >&2
      exit 1
    fi
    sleep 1
  done
  bash "$scripts/postgres-service-settings.sh" "$container" "$container"
  bash "$scripts/pg-connection-ceiling.sh" "$container"
  bash "$scripts/postgres-service-loopback.sh" "$container" "${ports[i]}"
done
printf 'containers=%s\n' "${containers[*]}" >> "$GITHUB_OUTPUT"
