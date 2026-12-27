#!/usr/bin/env bash
set -euo pipefail
set +x

: "${STORE_DSN:?Set STORE_DSN to the database to inventory}"
server=${DISPATCH_E2E_SERVER_BIN:-envoy-dispatch}
DATABASE_URL="$STORE_DSN" exec "$server" census --requirements
