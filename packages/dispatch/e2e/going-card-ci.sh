#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
output="$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"

source "$(dirname "${BASH_SOURCE[0]}")/playwright-junit.sh"

browser=(bun x playwright test --config e2e/playwright.config.ts --project=chromium --workers=1)
no_model='without an answer model'
playwright_junit_leg "$TEST_UNDECLARED_OUTPUTS_DIR/going-fake.xml" \
  env DISPATCH_E2E_MODELS=fake "${browser[@]}" e2e/going-agent-answer.e2e.ts e2e/going-answer.e2e.ts \
  --grep-invert "$no_model" --output "$output/fake"

playwright_junit_leg "$TEST_UNDECLARED_OUTPUTS_DIR/going-unconfigured.xml" \
  env -u DISPATCH_E2E_MODELS "${browser[@]}" e2e/going-answer.e2e.ts \
  --grep "$no_model" --output "$output/unconfigured"
