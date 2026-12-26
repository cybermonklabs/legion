#!/usr/bin/env bash
# migrate-database.sh <server> <database url> <web dist> [NAME=value ...]: the server's
# `migrate` against that database, with the settings run-server.sh serves it.
set -euo pipefail
server_bin=$1
database_url=$2
web_dist=$3
shift 3
export DATABASE_URL="$database_url" DISPATCH_WEB_DIST="$web_dist"
export DISPATCH_AGENT_TOKEN=e2e-token DISPATCH_IDENTITY=header:X-Dispatch-User
export DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1
export HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
[ "$#" -eq 0 ] || export "$@"
if [[ -n ${DISPATCH_E2E_MIGRATION_CWD:-} ]]; then
  cd -- "$DISPATCH_E2E_MIGRATION_CWD"
fi
unset DISPATCH_E2E_MIGRATION_CWD
# rigdocker: external dispatch-migrate - The caller supplies the server for migrations; only executability is checked.
exec "$server_bin" migrate
