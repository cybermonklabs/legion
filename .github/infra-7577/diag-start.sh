#!/usr/bin/env bash
# The start of the diagnostics every INFRA-7577 exposure carries, for a CI Postgres service.
#
# Usage: diag-start.sh alter <container>   before .github/scripts/pg-connection-ceiling.sh
#        diag-start.sh show <container>    after it
#
#   container  the service container id (${{ job.services.postgres.id }})
#
# alter  sets the two server settings the diagnostics need. They land in postgresql.auto.conf and
#        take effect at the restart that pg-connection-ceiling.sh makes, so the exposure pays for
#        no restart of its own:
#          backtrace_functions = 'ResourceOwnerEnlarge'  a BACKTRACE: block after each such error
#          log_error_verbosity = 'verbose'                each message carries its SQLSTATE and a LOCATION: line
# show   reads the settings back from the running server and prints them, max_connections among
#        them, and fails when either diagnostic setting is not what alter set (the restart did not
#        apply it).
set -euo pipefail

mode=${1:?alter or show}
container=${2:?the service container id}

case "$mode" in
  alter)
    docker exec "$container" psql -U postgres -c "alter system set backtrace_functions = 'ResourceOwnerEnlarge'"
    docker exec "$container" psql -U postgres -c "alter system set log_error_verbosity = 'verbose'"
    ;;
  show)
    settings=$(docker exec "$container" psql -U postgres -Atc "select name || '=' || setting from pg_settings where name in ('max_connections', 'backtrace_functions', 'log_error_verbosity', 'fsync', 'full_page_writes', 'synchronous_commit', 'server_version') order by name")
    while IFS= read -r setting; do
      echo "diag-start: ${setting}"
    done <<<"$settings"
    for want in backtrace_functions=ResourceOwnerEnlarge log_error_verbosity=verbose; do
      grep -qxF "$want" <<<"$settings" || {
        echo "diag-start: the server does not run with ${want}" >&2
        exit 1
      }
    done
    ;;
  *)
    echo "diag-start: the mode is alter or show, not ${mode}" >&2
    exit 2
    ;;
esac
