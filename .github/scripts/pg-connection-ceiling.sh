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
#
# It holds no number of its own: //packages/envoy/internal/dispatch/store/cmd/connections prints
# testlimits.FullSizeServerConnections, and this script adds only the server's own
# superuser_reserved_connections. Bazel builds and runs that program (`bazel run --config=ci`,
# after setup-bazel, so a leg takes it from the remote cache), not the runner's go, which would
# compile it and its modules into the job's Go caches. The server's max_connections is on its
# command line, which .github/scripts/postgres-service-settings.sh writes for every CI Postgres
# service, so this script changes nothing: it reads `show max_connections` and fails, naming both
# numbers, when the server allows less than the lane needs. A command-line setting outranks
# `alter system`, so an alter and a restart here could not raise it; the fix for that failure is the
# command line.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

container=${1:?the service container id}

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$repo_root/.github/scripts/ci-log-guard.sh"
target=//packages/envoy/internal/dispatch/store/cmd/connections
server=$(cd -- "$repo_root" && ci_log_guard_stderr bazel run --config=ci "$target") || {
  { printf '%s' "pg-connection-ceiling: bazel run --config=ci $target failed, so the connections the suite needs are unknown" | ci_log_command error || exit "$?"; }
  exit 1
}
case $server in
  '' | *[!0-9]*)
    { printf '%s' "pg-connection-ceiling: $target printed '${server}', which is no number" | ci_log_command error || exit "$?"; }
    exit 1
    ;;
esac
reserved=$(docker exec "$container" psql -U postgres -Atc "select current_setting('superuser_reserved_connections')")
want=$((server + reserved))
allowed=$(docker exec "$container" psql -U postgres -Atc "show max_connections")
case $allowed in
  '' | *[!0-9]*)
    { printf '%s' "pg-connection-ceiling: the service answered '${allowed}' for max_connections, which is no number" | ci_log_command error || exit "$?"; }
    exit 1
    ;;
esac

echo "pg-connection-ceiling: ${server} connections the suite needs (testlimits.FullSizeServerConnections) + ${reserved} reserved for superusers = ${want}; the service allows ${allowed}"
[ "$allowed" -ge "$want" ] || {
  { printf '%s' "pg-connection-ceiling: the service allows ${allowed} connections, and this lane needs ${want}. Raise max_connections in .github/scripts/postgres-service-settings.sh to at least ${want}, and every Postgres service's command: line with it (check-workflow-files.sh names each one)." | ci_log_command error || exit "$?"; }
  exit 1
}
