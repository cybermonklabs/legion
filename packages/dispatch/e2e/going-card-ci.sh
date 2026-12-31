#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
output="$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?the target must declare the prebuilt PostgreSQL cluster}"

: "${XML_OUTPUT_FILE:?Bazel must supply a report path}"
reports="${TEST_TMPDIR:?Bazel must supply a private test directory}/reports"
mkdir -p "$reports"

browser=(bun x playwright test --config e2e/playwright.config.ts --project=chromium --workers=1)
status=0
run() {
  local name=$1
  shift
  env XML_OUTPUT_FILE="$reports/$name.xml" "$@" --output "$output/$name" || status=$?
  if [[ -f "$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json" ]]; then
    mv -- "$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json" "$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report-$name.json"
  fi
}

no_model='without an answer model'
delayed='delaying the card stream by six seconds breaks the first-word assertion'
run fake env DISPATCH_E2E_MODELS=fake "${browser[@]}" \
  e2e/going-agent-answer.e2e.ts e2e/going-answer.e2e.ts e2e/bar-latency.e2e.ts \
  --grep "going-(agent-)?answer\.e2e\.ts|$delayed" --grep-invert "$no_model"
run unconfigured env -u DISPATCH_E2E_MODELS "${browser[@]}" e2e/going-answer.e2e.ts \
  --grep "$no_model"

python3 e2e/junit-join.py "$XML_OUTPUT_FILE" "$reports/fake.xml" "$reports/unconfigured.xml" || status=1
exit "$status"
