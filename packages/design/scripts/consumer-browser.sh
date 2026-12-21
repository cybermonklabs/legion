#!/usr/bin/env bash
# The consumer page's browser rows, the command of //packages/design:consumer_browser: the
# Playwright run of playwright.config.ts (Chromium and WebKit), with the records ci-ok's browser
# row accounting (packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts) owes a target whose
# tags are e2e-lane:design-consumer and e2e-shard:1, named for its identity design-consumer-shard-1,
# in Bazel's undeclared test outputs: blob-report/report-<identity>.zip, rows/<identity>.txt (its
# row count), rows/<identity>.seconds (the seconds the run took) and its two row lists,
# rows/<identity>.selection.jsonl and rows/<identity>.ran.jsonl (scripts/row-lists.ts). After the
# run, Dispatch's row-count check (packages/dispatch/e2e/tools/blob-rows.ts) fails the target where
# this attempt wrote no blob report or row lists, or where the blob report holds another number of
# rows than the run printed; Playwright's failure stands whatever that check finds.
#
# Run from packages/design, by the target (a test-browser leg, whose image holds the browsers at
# PLAYWRIGHT_BROWSERS_PATH), or by hand with TEST_UNDECLARED_OUTPUTS_DIR and TEST_TMPDIR set.
set -euo pipefail

leg=design-consumer-shard-1
out=${TEST_UNDECLARED_OUTPUTS_DIR:?the target sets the undeclared outputs directory}
work=${TEST_TMPDIR:?the target sets its temporary directory}
mkdir -p "$out/blob-report" "$out/rows"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
export DESIGN_CONSUMER_ROWS_DIR="$out/rows"
export DESIGN_CONSUMER_LEG="$leg"
export TMPDIR="$work"

set +e
bun x playwright test --config playwright.config.ts --workers 4 \
  --reporter=list,blob,./scripts/row-lists.ts 2>&1 | tee "$work/playwright-log.txt"
status=${PIPESTATUS[0]}
set -e

sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$out/rows/$leg.txt"
# A run that selected no row has shown nothing, whatever Playwright's status says.
if [ "$status" -eq 0 ] && [ ! -s "$out/rows/$leg.selection.jsonl" ]; then
  echo "::error::$leg selected no rows" >&2
  status=1
fi
# The check reads the outputs directory this script writes, not a RUNNER_TEMP a caller may pass.
rows_status=0
(cd ../dispatch && env -u RUNNER_TEMP bun e2e/tools/blob-rows.ts shard "$leg") || rows_status=$?
[ "$status" -ne 0 ] || status=$rows_status
printf '%s\n' "$SECONDS" > "$out/rows/$leg.seconds"
exit "$status"
