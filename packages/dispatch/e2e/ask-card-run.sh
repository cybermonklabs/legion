#!/usr/bin/env bash
# //packages/dispatch:e2e_ask_card: the ask card's Rewrite, Define, menu and Quote reply specs in
# Chromium and the iPhone project (`bun run e2e:ask-card:run`).
#
# The stack's Postgres starts from the PostgreSQL 18 tree the target declares: its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). The run's traces go to the
# target's undeclared outputs, beside the JSON report e2e/playwright.config.ts writes there.
#
# TZ=UTC, DISPATCH_E2E_GROUP_BROKER=0 and e2e/own-network.sh for the reasons e2e/embedder-run.sh
# gives.
#
# Run from packages/dispatch, as the target runs it (bazel/bun/runner.sh, directory
# packages/dispatch), after .github/scripts/dispatch-browser-built-inputs.sh has exported the built
# programs.
set -euo pipefail

: "${PGBIN:?e2e/ask-card-run.sh starts the stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
echo "e2e/ask-card-run.sh: the stack's Postgres starts from $DISPATCH_E2E_PG_BIN" >&2
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_ask_card}

mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/ld-debug"
export LD_DEBUG=libs LD_DEBUG_OUTPUT="$TEST_UNDECLARED_OUTPUTS_DIR/ld-debug/ld"
exec e2e/own-network.sh bun run e2e:ask-card:run -- --output "$output"
