#!/usr/bin/env bash
# Run from packages/dispatch after dispatch-browser-built-inputs.sh exports the app and listener.
set -euo pipefail

: "${PGBIN:?the Bazel postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN=$PGBIN
export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc DISPATCH_E2E_GITHUB_EVENTS=1

run() {
  bunx playwright test --config e2e/playwright.config.ts --workers=1 "$@"
}

for mode in on off; do
  export DISPATCH_E2E_GITHUB_BODIES=
  if [[ $mode == on ]]; then export DISPATCH_E2E_GITHUB_BODIES=1; fi
  output=$TEST_UNDECLARED_OUTPUTS_DIR/$mode
  mkdir -p "$output"
  TEST_UNDECLARED_OUTPUTS_DIR= run --list "$@"
  TEST_UNDECLARED_OUTPUTS_DIR=$output run --output "$output/test-results" "$@"
done
