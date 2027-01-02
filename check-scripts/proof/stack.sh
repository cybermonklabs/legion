#!/usr/bin/env bash
# stack.sh <tree> <binary> <database-url> <exports-file>: one harness of a tree, until TERM
set -euo pipefail
cd "$1/packages/dispatch"
export DISPATCH_E2E_SERVER_BIN="$2" DATABASE_URL="$3" DISPATCH_E2E_WEB_DIST="${5:-$1/packages/dispatch/web/dist}"
unset NATS_URLS ENVOY_URL DISPATCH_URL DISPATCH_TOKEN || true
export DISPATCH_E2E_REAL_BROKER=0
exec bun e2e/harness-up.ts >"$4"
