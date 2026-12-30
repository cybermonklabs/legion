#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
output="$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"

browser=(bun x playwright test --config e2e/playwright.config.ts --project=chromium --workers=1)
no_model='without an answer model'
failed=()
DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake "${browser[@]}" e2e/going-agent-answer.e2e.ts e2e/going-answer.e2e.ts \
  --grep-invert "$no_model" --output "$output/fake" || failed+=(fake)

env -u DISPATCH_E2E_MODELS -u DISPATCH_E2E_DECISIONS "${browser[@]}" e2e/going-answer.e2e.ts \
  --grep "$no_model" --output "$output/unconfigured" || failed+=(unconfigured)

DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake "${browser[@]}" --project=iphone \
  e2e/going-page-parts.e2e.ts --output "$output/page-parts" || failed+=(page-parts)

DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake "${browser[@]}" --project=iphone \
  e2e/going-history.e2e.ts --output "$output/history" || failed+=(history)

if ((${#failed[@]} > 0)); then
  echo "going-card-ci: these parts failed: ${failed[*]}" >&2
  exit 1
fi
