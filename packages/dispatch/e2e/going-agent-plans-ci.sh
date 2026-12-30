#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"

read -r -a specs <<<"${AGENT_PLAN_SPECS:?the target must name the spec files it runs}"

DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake bun x playwright test \
  --config e2e/playwright.config.ts --project=chromium --workers=1 \
  "${specs[@]}" --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results/agent-plans"
