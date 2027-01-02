#!/usr/bin/env bash
# migrate-database.sh <server> <web dist> [NAME=value ...]: the server's `migrate` against the
# database of DATABASE_URL, with the settings run-server.sh serves it.
set -euo pipefail
server_bin=$1
web_dist=$2
shift 2
: "${DATABASE_URL:?DATABASE_URL must name the database that the server migrates}"
export DATABASE_URL DISPATCH_WEB_DIST="$web_dist"
export DISPATCH_AGENT_TOKEN=e2e-token DISPATCH_IDENTITY=header:X-Dispatch-User
export DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1
export HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
[ "$#" -eq 0 ] || export "$@"
if [[ -n ${DISPATCH_E2E_MIGRATION_CWD:-} ]]; then
  cd -- "$DISPATCH_E2E_MIGRATION_CWD"
fi
unset DISPATCH_E2E_MIGRATION_CWD
exec "$server_bin" migrate
