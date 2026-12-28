#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?Bazel must supply PostgreSQL}"
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}
export DISPATCH_E2E_PG_BIN=$PGBIN
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"
export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc DISPATCH_E2E_GITHUB_EVENTS=1

args=(test --config e2e/playwright.config.ts --workers=1 "$@"
  e2e/github-bodies.multiprocess.e2e.ts)
for mode in on off; do
  export DISPATCH_E2E_GITHUB_BODIES=
  if [[ $mode == on ]]; then DISPATCH_E2E_GITHUB_BODIES=1; fi
  reports=$out/$mode
  mkdir -p "$reports"
  TEST_UNDECLARED_OUTPUTS_DIR= XML_OUTPUT_FILE= node node_modules/@playwright/test/cli.js "${args[@]}" --list
  TEST_UNDECLARED_OUTPUTS_DIR=$reports \
    node node_modules/@playwright/test/cli.js "${args[@]}" --output "$reports/test-results"
done
