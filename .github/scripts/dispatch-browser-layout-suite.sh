#!/usr/bin/env bash
# The complete nesting-layout specs on four real-stack workers, beside the regular shards.
# Run from packages/dispatch:
#   ../../.github/scripts/dispatch-browser-layout-suite.sh <connections>
# The layout job of dispatch-browser.yaml supplies the downloaded binaries, dashboard, browser
# container, PostgreSQL binaries and connections output. Reports and samples use the same paths
# as the alone legs, so their record script and the lane's merge readers need no second format.
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "::error::dispatch-browser-layout-suite.sh takes the Postgres connection limit: <connections>"
  exit 1
fi
connections=$1
export TMPDIR="$RUNNER_TEMP"
mkdir -p "$RUNNER_TEMP/leg-report/rows" "$RUNNER_TEMP/dispatch-e2e-record"
"$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true' EXIT
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
export DISPATCH_E2E_PG_CONNECTIONS=$connections
export DISPATCH_E2E_SERVER_BIN="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker/dispatch"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$RUNNER_TEMP/leg-report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME=report-layout.zip
# The project owns these files in full and sets `retries: 0`. Explicit file filters also let
# harness-real-broker.ts see that this run reaches no broker-approval row, without a harness API.
# A command-line reporter replaces the configured reporters: keep failure reporting and the
# module-timing preload as on the alone leg. The list reporter supplies the merge's row count.
# Keep the suite's status across tee and write the count and sampler readings even on failure.
rm -f "$RUNNER_TEMP/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium-layout \
      'e2e/(deep-layout|margin-ask-layout|shallow-layout)\.e2e\.ts$' --workers=4 \
      --reporter=list,blob,./e2e/failure-reporter.ts 2>&1 ||
    echo "$?" > "$RUNNER_TEMP/suite-status"; } | tee "$RUNNER_TEMP/playwright-log.txt"
status=0
[ ! -f "$RUNNER_TEMP/suite-status" ] || status=$(cat "$RUNNER_TEMP/suite-status")
kill "$sampler" 2>/dev/null || true
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$RUNNER_TEMP/playwright-log.txt" |
  tail -n 1 > "$RUNNER_TEMP/leg-report/rows/layout.txt"
"$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" chromium-layout
exit "$status"
