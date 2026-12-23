#!/usr/bin/env bash
set -euo pipefail

container=${1:?the service container id}

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
target=//packages/envoy/internal/dispatch/store/cmd/connections
server=$(cd -- "$repo_root" && bazel run --config=ci "$target") || {
  echo "::error::pg-connection-ceiling: bazel run --config=ci $target failed, so the connections the suite needs are unknown"
  exit 1
}
case $server in
  '' | *[!0-9]*)
    echo "::error::pg-connection-ceiling: $target printed '${server}', which is no number"
    exit 1
    ;;
esac
reserved=$(docker exec "$container" psql -U postgres -Atc "select current_setting('superuser_reserved_connections')")
want=$((server + reserved))
allowed=$(docker exec "$container" psql -U postgres -Atc "show max_connections")
case $allowed in
  '' | *[!0-9]*)
    echo "::error::pg-connection-ceiling: the service answered '${allowed}' for max_connections, which is no number"
    exit 1
    ;;
esac

echo "pg-connection-ceiling: ${server} connections the suite needs (testlimits.FullSizeServerConnections) + ${reserved} reserved for superusers = ${want}; the service allows ${allowed}"
[ "$allowed" -ge "$want" ] || {
  echo "::error::pg-connection-ceiling: the service allows ${allowed} connections, and this lane needs ${want}. Raise max_connections in .github/scripts/postgres-service-settings.sh to at least ${want}, and every Postgres service's command: line with it (check-workflow-files.sh names each one)."
  exit 1
}
