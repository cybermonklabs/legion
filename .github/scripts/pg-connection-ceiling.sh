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
# or:    pg-connection-ceiling.sh --room
#   prints the room alone
#
# The room is what the settings promise beyond the reserve: the max_connections of
# .github/scripts/postgres-service-settings.sh's command line, which every CI Postgres service
# carries, less Postgres's default superuser_reserved_connections of 3, which no command line
# sets. //.github/scripts:pg_connection_ceiling_test holds testlimits.FullSizeServerConnections,
# as //packages/envoy/internal/dispatch/store/cmd/connections prints it, at or below the room, so a
# change to the pools that outgrows it fails that test, which names both numbers; the remote cache
# serves its result to every run whose inputs match. No file holds the lane's number. A leg used to
# build and run that program here (`bazel run --config=ci`), the first Bazel analysis of a
# test-x86_64 leg: 26 s at the median of the 14 test-x86_64 legs of pull request run 50698644117,
# and 15 s of its 12 test-arm64 legs, for a number only a change to the code moves.
# On the leg this script reads the server's own max_connections and superuser_reserved_connections
# and fails, naming each number, when the server allows less than the room beyond its own reserve.
# It changes nothing: a command-line setting outranks `alter system`, so an alter and a restart here
# could not raise it; the fix for that failure is the command line.
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# Postgres's default superuser_reserved_connections, which postgres-service-settings.sh leaves unset.
default_reserve=3

# number <what> <value>: fails unless value is a whole number.
number() {
  case $2 in
    '' | *[!0-9]*)
      echo "::error::pg-connection-ceiling: $1 is '$2', which is no number"
      exit 1
      ;;
  esac
}

line=$(bash "$script_dir/postgres-service-settings.sh" --command)
ceiling=$(sed -n 's/.* -c max_connections=\([^ ]*\).*/\1/p' <<<"$line")
number "the max_connections of postgres-service-settings.sh's command line ($line)" "$ceiling"
room=$((ceiling - default_reserve))

if [ "${1:-}" = --room ]; then
  [ "$#" -eq 1 ] || {
    echo "usage: pg-connection-ceiling.sh <container> | --room" >&2
    exit 2
  }
  echo "$room"
  exit 0
fi
container=${1:?the service container id}

reserved=$(docker exec "$container" psql -U postgres -Atc "select current_setting('superuser_reserved_connections')")
number "the service's superuser_reserved_connections" "$reserved"
allowed=$(docker exec "$container" psql -U postgres -Atc "show max_connections")
number "the service's max_connections" "$allowed"

echo "pg-connection-ceiling: the service allows ${allowed} with ${reserved} reserved for superusers, $((allowed - reserved)) beyond the reserve; the settings' room is ${ceiling} less the default reserve of ${default_reserve} = ${room}, which pg_connection_ceiling_test holds at or above testlimits.FullSizeServerConnections"
[ $((allowed - reserved)) -ge "$room" ] || {
  echo "::error::pg-connection-ceiling: the service allows $((allowed - reserved)) connections beyond its reserve (${allowed} with ${reserved} reserved), and the lane needs the settings' room of ${room}. Start the service with postgres-service-settings.sh's command line (check-workflow-files.sh names each service that does not), with no larger superuser_reserved_connections."
  exit 1
}
