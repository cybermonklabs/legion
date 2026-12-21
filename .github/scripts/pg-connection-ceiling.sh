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
# Usage: pg-connection-ceiling.sh <container>
#   container  the service container id (${{ job.services.postgres.id }})
# or:    pg-connection-ceiling.sh --suite
#   prints the lane's number alone
#
# The lane's number is `suite` below, testlimits.FullSizeServerConnections, and this script adds
# only the server's own superuser_reserved_connections. //.github/scripts:pg_connection_ceiling_test
# holds `suite` to what //packages/envoy/internal/dispatch/store/cmd/connections prints, so a change
# that moves the number fails that test, which names this line; the remote cache serves its result
# to every run whose inputs match. A leg used to build and run that program here (`bazel run
# --config=ci`), the first Bazel analysis of a test-x86_64 leg: 26 s at the median of the 14
# test-x86_64 legs of pull request run 50698644117, and 15 s of its 12 test-arm64 legs, for a
# number only a change to the code moves. The server's max_connections is on its command line,
# which .github/scripts/postgres-service-settings.sh writes for every CI Postgres service, so this
# script changes nothing: it reads `show max_connections` and fails, naming both numbers, when the
# server allows less than the lane needs. A command-line setting outranks `alter system`, so an
# alter and a restart here could not raise it; the fix for that failure is the command line.
set -euo pipefail

# testlimits.FullSizeServerConnections; pg_connection_ceiling_test holds it to the code.
suite=1052

if [ "${1:-}" = --suite ]; then
  [ "$#" -eq 1 ] || {
    echo "usage: pg-connection-ceiling.sh <container> | --suite" >&2
    exit 2
  }
  echo "$suite"
  exit 0
fi
container=${1:?the service container id}

reserved=$(docker exec "$container" psql -U postgres -Atc "select current_setting('superuser_reserved_connections')")
want=$((suite + reserved))
allowed=$(docker exec "$container" psql -U postgres -Atc "show max_connections")
case $allowed in
  '' | *[!0-9]*)
    echo "::error::pg-connection-ceiling: the service answered '${allowed}' for max_connections, which is no number"
    exit 1
    ;;
esac

echo "pg-connection-ceiling: ${suite} connections the suite needs (testlimits.FullSizeServerConnections) + ${reserved} reserved for superusers = ${want}; the service allows ${allowed}"
[ "$allowed" -ge "$want" ] || {
  echo "::error::pg-connection-ceiling: the service allows ${allowed} connections, and this lane needs ${want}. Raise max_connections in .github/scripts/postgres-service-settings.sh to at least ${want}, and every Postgres service's command: line with it (check-workflow-files.sh names each one)."
  exit 1
}
