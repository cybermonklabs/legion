#!/usr/bin/env bash
# The consumer page's browser rows, the command of //packages/design:consumer_browser: the
# Playwright run of playwright.config.ts (Chromium and WebKit), with the record ci-ok's browser row
# accounting owes an alone target (packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts):
# blob-report/report-alone-design-consumer.zip and rows/alone-design-consumer.txt, its row count,
# in Bazel's undeclared test outputs.
#
# Run from packages/design, by the target (a test-browser leg, whose image holds the browsers at
# PLAYWRIGHT_BROWSERS_PATH), or by hand with TEST_UNDECLARED_OUTPUTS_DIR and TEST_TMPDIR set.
set -euo pipefail

project=design-consumer
out=${TEST_UNDECLARED_OUTPUTS_DIR:?the target sets the undeclared outputs directory}
work=${TEST_TMPDIR:?the target sets its temporary directory}
mkdir -p "$out/blob-report" "$out/rows"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
export TMPDIR="$work"
# The run's status is carried in a file, so the pipe through tee keeps it.
rm -f "$work/status"
{ bunx playwright test --config playwright.config.ts --reporter=list,blob 2>&1 ||
  echo "$?" > "$work/status"; } | tee "$work/playwright-log.txt"
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$out/rows/alone-$project.txt"
status=0
[ ! -f "$work/status" ] || status=$(cat "$work/status")
exit "$status"
