#!/usr/bin/env bash
# Check that a CI Postgres service allows the connections a Dispatch test lane needs.
#
# A lane's server must allow testlimits.FullSizeServerConnections
# (packages/envoy/internal/dispatch/testlimits) beyond its own superuser_reserved_connections. On a
# smaller server the rows that need production's pool sizes refuse by name (requireProductionPools,
# packages/envoy/cmd/dispatch/connection_ceiling_test.go). A server smaller than the processes open
# would not fail where the size is wrong, but later, as a 53300 refusal (`remaining connection
# slots are reserved for roles with the SUPERUSER attribute`) inside a room, a lease or a socket,
# and nothing in the failure would name the cause.
#
# Usage: pg-connection-ceiling.sh <container> [--bazel]
#   container  the service container id (${{ job.services.postgres.id }})
#   --bazel    build and run the connections command with Bazel (`bazel run --config=ci`), in a
#              job whose Bazel is set up and whose host go may refuse to run: a leg of ci.yaml's
#              test jobs whose part holds no test tagged host-go (ci-leg.sh hostgo) restored no Go
#              cache, so `go run` there would refuse, and would have built from nothing. Without
#              it, `go run` with the job's host go.
#
# It holds no number of its own: internal/dispatch/store/cmd/connections prints
# testlimits.FullSizeServerConnections, and this script adds only the server's own
# superuser_reserved_connections. The server's max_connections is on its command line, which
# .github/scripts/postgres-service-settings.sh writes for every CI Postgres service, so this
# script changes nothing: it reads `show max_connections` and fails, naming both numbers, when
# the server allows less than the lane needs. A command-line setting outranks `alter system`, so
# an alter and a restart here could not raise it; the fix for that failure is the command line.
set -euo pipefail

container=${1:?the service container id}
case ${2:-} in
  '' | --bazel) ;;
  *)
    echo "::error::pg-connection-ceiling: usage: pg-connection-ceiling.sh <container> [--bazel], not '$2'"
    exit 2
    ;;
esac

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
if [ "${2:-}" = --bazel ]; then
  server=$(cd -- "$repo_root" && bazel run --config=ci --noshow_progress //packages/envoy/internal/dispatch/store/cmd/connections)
else
  server=$(cd -- "$repo_root/packages/envoy" && go run ./internal/dispatch/store/cmd/connections)
fi
case $server in
  '' | *[!0-9]*)
    echo "::error::pg-connection-ceiling: the connections command printed '${server}', which is no number"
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
