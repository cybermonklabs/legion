#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?Bazel must supply PostgreSQL}"
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}
export DISPATCH_E2E_PG_BIN=$PGBIN TZ=UTC DISPATCH_E2E_GROUP_BROKER=0 DISPATCH_E2E_ROSTER_UNCACHED=0
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?Bazel must supply runfiles}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?Bazel must supply the migrated PostgreSQL template}"
exec node node_modules/@playwright/test/cli.js test --config e2e/playwright.config.ts \
  --project=chromium-every-page-tables --workers=1 --retries=0 --output "$out/test-results" \
  e2e/every-page-tables.e2e.ts
