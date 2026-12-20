#!/usr/bin/env bash
# The rows of e2e/conversation-large.e2e.ts on the alone job's runner. It writes under
# $RUNNER_TEMP/row1626-pace because .github/workflows/row1626-pace.yaml uploads that directory.
set -euo pipefail
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"
work=${RUNNER_TEMP:?}/row1626-pace
mkdir -p "$work"
export TMPDIR=$work DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
export PLAYWRIGHT_JSON_OUTPUT_NAME=$work/report.json
# No --grep: rows A, B and C run in their order, so row C's steps are timed too.
bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 \
  --retries=0 --reporter=list,json --output "$work/test-results" \
  e2e/conversation-large.e2e.ts | tee "$work/list.txt"
