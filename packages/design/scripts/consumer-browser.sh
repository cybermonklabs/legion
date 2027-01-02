#!/usr/bin/env bash
set -euo pipefail

leg_number=${1:?consumer-browser.sh: give the target shard number}
project=${2:?consumer-browser.sh: give the Playwright project (chromium or webkit)}
shard=${3:?consumer-browser.sh: give the project shard as <n>/<total>}
leg=design-consumer-shard-$leg_number
out=${TEST_UNDECLARED_OUTPUTS_DIR:?the target sets the undeclared outputs directory}
work=${TEST_TMPDIR:?the target sets its temporary directory}
export DESIGN_CONSUMER_BUILT=$PWD/consumer_page
mkdir -p "$out/blob-report" "$out/rows"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
export DESIGN_CONSUMER_ROWS_DIR="$out/rows"
export DESIGN_CONSUMER_LEG="$leg"
export TMPDIR="$work"

reporters=list,blob,./scripts/row-lists.ts
if [[ -n ${XML_OUTPUT_FILE:-} ]]; then
  reporters+=,../dispatch/e2e/failure-reporter.ts,junit
  export PLAYWRIGHT_JUNIT_OUTPUT_FILE=$XML_OUTPUT_FILE
  export PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1
  export PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1
fi

set +e
bun x playwright test --config playwright.config.ts --project "$project" --workers 4 --shard "$shard" \
  --reporter="$reporters" 2>&1 | tee "$work/playwright-log.txt"
status=${PIPESTATUS[0]}
set -e

sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$out/rows/$leg.txt"
if [ "$status" -eq 0 ] && [ ! -s "$out/rows/$leg.selection.jsonl" ]; then
  echo "::error::$leg selected no rows" >&2
  status=1
fi
printf '%s\n' "$SECONDS" > "$out/rows/$leg.seconds"
exit "$status"
