#!/usr/bin/env bash
set -euo pipefail

blobs="$RUNNER_TEMP/selected-blobs/blob-report"
if [ ! -d "$blobs" ] || [ -z "$(ls -A "$blobs" 2>/dev/null)" ]; then
  echo "::error::no leg uploaded a blob report, so there is nothing to merge;" \
    "the reading below names the legs that owed one"
  exit 1
fi
export PLAYWRIGHT_HTML_OUTPUT_DIR="$RUNNER_TEMP/report-html"
export PLAYWRIGHT_HTML_OPEN=never
export PLAYWRIGHT_JSON_OUTPUT_NAME="$RUNNER_TEMP/report.json"
merge_config=$(mktemp -d "$RUNNER_TEMP/playwright-merge.XXXXXXXX")/playwright.config.cjs
test_dir=$(jq -cn --arg path "$PWD/e2e" '$path')
printf 'module.exports = { testDir: %s };\n' "$test_dir" > "$merge_config"
status=0
bunx playwright merge-reports --config "$merge_config" --reporter=html,json,list "$blobs" || status=$?
if [ ! -f "$RUNNER_TEMP/report.json" ]; then
  echo "::error::merge-reports wrote no JSON report (it exited $status), so the legs'" \
    "blob reports could not be joined"
  exit 1
fi
