#!/usr/bin/env bash
# Check that the Postgres a shard's Dispatch lanes reach allows the connections they need.
#
# A lane's server must allow testlimits.FullSizeServerConnections
# (packages/envoy/internal/dispatch/testlimits) beyond its own superuser_reserved_connections. On a
# smaller server the rows that need production's pool sizes refuse by name (requireProductionPools,
# packages/envoy/cmd/dispatch/connection_ceiling_test.go). A server smaller than the processes open
# would not fail where the size is wrong, but later, as a 53300 refusal (`remaining connection
# slots are reserved for roles with the SUPERUSER attribute`) inside a room, a lease or a socket,
# and nothing in the failure would name the cause.
#
# Usage: pg-connection-ceiling.sh, with no argument. It runs as the test
# //.github/ci/jobs:pg_connection_ceiling, which gives it these (its BUILD comment says what its
# result is cached by):
#   DISPATCH_TEST_DATABASE_URL  the server the lanes' tests reach: the shard job's env: sets it, and
#                               .bazelrc's ci configuration passes it to every test
#   DISPATCH_CONNECTIONS_BIN    the connections command (internal/dispatch/store/cmd/connections
#                               of packages/envoy), as Bazel built it
#   PGBIN                       the directory of the pinned psql (@postgresql//:psql)
#   PG_URL_LIB                  packages/envoy/scripts/lib/pg-url.sh, whose pg_url_run hands psql
#                               the URL without its password and the password in PGPASSWORD, so
#                               no process argument or log line holds it
#
# It holds no number of its own: the connections command prints
# testlimits.FullSizeServerConnections, and this script adds only the server's own
# superuser_reserved_connections. The server's max_connections is on its command line, which
# .github/scripts/postgres-service-settings.sh writes for every CI Postgres service, so this
# script changes nothing: it reads `show max_connections` and fails, naming both numbers, when
# the server allows less than the lanes need. A command-line setting outranks `alter system`, so
# an alter and a restart here could not raise it; the fix for that failure is the command line.
# An argument, a variable it is not given, a read that fails and an answer that is no number fail
# it too.
set -euo pipefail
# The pg_url_run call expands the URL before the helper can disable tracing.
[[ $- != *x* ]] || { set +x; } 2>/dev/null

fail() {
  echo "::error::pg-connection-ceiling: $1"
  exit 1
}

[ "$#" -eq 0 ] || fail "it takes no argument, and was given $#: it reads the server DISPATCH_TEST_DATABASE_URL names"
for variable in DISPATCH_TEST_DATABASE_URL DISPATCH_CONNECTIONS_BIN PGBIN PG_URL_LIB; do
  [ -n "${!variable:-}" ] ||
    fail "${variable} is not set: //.github/ci/jobs:pg_connection_ceiling sets it, DISPATCH_TEST_DATABASE_URL from the shard job's env: under --config=ci"
done

# shellcheck source-path=SCRIPTDIR/../.. source=packages/envoy/scripts/lib/pg-url.sh
. "$PG_URL_LIB"

# number <what> <value>: fails unless value is a whole number, written as Postgres writes one.
number() {
  [[ $2 =~ ^(0|[1-9][0-9]*)$ ]] || fail "$1 is '$2', which is no number"
}

server=$("$DISPATCH_CONNECTIONS_BIN") || fail "the connections command failed, so the connections the suite needs are unknown"
number "the connections command's answer (testlimits.FullSizeServerConnections)" "$server"

# One psql for both settings: it prints one line per -c, in order.
# PGHOSTADDR would override the host in the declared DSN.
unset PGHOSTADDR
answer=$(pg_url_run "$DISPATCH_TEST_DATABASE_URL" "$PGBIN/psql" -XAt -v ON_ERROR_STOP=1 \
  -c 'show superuser_reserved_connections' -c 'show max_connections') ||
  fail "psql could not read superuser_reserved_connections and max_connections from the server DISPATCH_TEST_DATABASE_URL names"
mapfile -t values <<<"$answer"
[ "${#values[@]}" -eq 2 ] || fail "psql answered ${#values[@]} lines for superuser_reserved_connections and max_connections, not 2"
reserved=${values[0]}
allowed=${values[1]}
number "the server's superuser_reserved_connections" "$reserved"
number "the server's max_connections" "$allowed"

want=$((server + reserved))
echo "pg-connection-ceiling: ${server} connections the suite needs (testlimits.FullSizeServerConnections) + ${reserved} reserved for superusers = ${want}; the server allows ${allowed}"
[ "$allowed" -ge "$want" ] ||
  fail "the server allows ${allowed} connections, and the Dispatch lanes need ${want}. Raise max_connections in .github/scripts/postgres-service-settings.sh to at least ${want}, every Postgres service's command: line with it (check-workflow-files.sh names each one), and .bazelrc's LEGION_SERVICE_SETTINGS (check-ci-images.sh holds it to them)."
