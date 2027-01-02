#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
output="$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"

browser=(bun x playwright test --config e2e/playwright.config.ts --project=chromium --workers=1)
no_model='without an answer model'
case "${1:?name the models: fake or none}" in
fake)
  export DISPATCH_E2E_MODELS=fake DISPATCH_E2E_DECISIONS=fake
  status=0
  "${browser[@]}" e2e/going-agent-answer.e2e.ts e2e/going-answer.e2e.ts --grep-invert "$no_model" --output "$output/answers" || status=$?
  "${browser[@]}" e2e/going-run-controls.e2e.ts --output "$output/run-controls" || status=$?
  exit "$status"
  ;;
none)
  unset DISPATCH_E2E_MODELS DISPATCH_E2E_DECISIONS
  "${browser[@]}" e2e/going-answer.e2e.ts --grep "$no_model" --output "$output"
  ;;
*)
  printf 'no models are named %s: fake or none\n' "$1" >&2
  exit 1
  ;;
esac
