#!/usr/bin/env bash
# The consumer page's browser rows, the command of //packages/design:consumer_browser: the
# Playwright run of playwright.config.ts (Chromium and WebKit), with the records ci-ok's browser
# row accounting (packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts) owes a target whose
# tags are e2e-lane:design-consumer and e2e-shard:1, named for its identity design-consumer-shard-1,
# in Bazel's undeclared test outputs: blob-report/report-<identity>.zip, rows/<identity>.txt (its
# row count), rows/<identity>.seconds (the seconds the run took) and its two row lists,
# rows/<identity>.selection.jsonl and rows/<identity>.ran.jsonl (scripts/row-lists.ts).
#
# Run from packages/design. Bazel supplies both browsers; the optional argument names its WebKit
# tree. A manual run can omit it to use the Playwright install.
set -euo pipefail

leg=design-consumer-shard-1
out=${TEST_UNDECLARED_OUTPUTS_DIR:?the target sets the undeclared outputs directory}
work=${TEST_TMPDIR:?the target sets its temporary directory}
if (($# != 0)); then
  webkit_config=${TEST_SRCDIR:?Bazel must provide the runfiles directory}/$1
  webkit=("${webkit_config%/*}"/webkit-*/pw_run.sh)
  if ((${#webkit[@]} != 1)) || [[ ! -x ${webkit[0]} ]]; then
    echo "consumer-browser.sh: expected one executable WebKit launcher next to $webkit_config" >&2
    exit 2
  fi
  export DESIGN_CONSUMER_WEBKIT=${webkit[0]}
fi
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
printf '%s\n' "$SECONDS" > "$out/rows/$leg.seconds"
exit "$status"
