#!/usr/bin/env bash
set -euo pipefail

shard=${1:?consumer-browser.sh: give the shard as <n>/<total>}
shift
leg=design-consumer-shard-${shard%/*}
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
export DESIGN_CONSUMER_BUILT=$PWD/consumer_page
mkdir -p "$out/blob-report" "$out/rows"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
export DESIGN_CONSUMER_ROWS_DIR="$out/rows"
export DESIGN_CONSUMER_LEG="$leg"
export TMPDIR="$work"

set +e
bun x playwright test --config playwright.config.ts --workers 4 --shard "$shard" \
  --reporter=list,blob,./scripts/row-lists.ts 2>&1 | tee "$work/playwright-log.txt"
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
