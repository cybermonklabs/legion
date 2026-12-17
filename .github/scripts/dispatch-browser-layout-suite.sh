#!/usr/bin/env bash
# The layout leg of the Dispatch browser suite: the complete nesting-layout specs
# (deep-layout, margin-ask-layout and shallow-layout) in Playwright's `chromium-layout` project on
# four real-stack workers, apart from the spec groups, the row count the merge job reads, and the
# memory and CPU sampler this leg starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-layout-suite.sh
#
# The target //packages/dispatch:e2e_layout runs it from packages/dispatch, the root the
# Playwright config path and the reporter path below are read from. What Bazel built for the leg
# reaches it in the variables .github/scripts/dispatch-browser-built-inputs.sh exports, which the
# target's command runs first: the web dist, the server run-server.sh executes and the connections
# the stacks' Postgres must allow.
#
# The target's identity is `e2e-project:chromium-layout`, so its blob report and row count carry
# the names ci-ok's browser row accounting owes a project target
# (packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts): `report-alone-chromium-layout.zip`
# and `rows/alone-chromium-layout.txt`. The nightly's merge job reads them under the same names.
#
# A target without RUNNER_TEMP writes under a short private directory and keeps its report and
# record in Bazel's undeclared outputs. With RUNNER_TEMP, the workflow uploads them.
#
# Run from packages/dispatch with the built-input variables set:
#   ../../.github/scripts/dispatch-browser-layout-suite.sh
# CI runs it in ci.yaml's test-browser legs and in dispatch-browser.yaml's layout job, at the step
# "Browser-test the complete nesting-layout specs".
set -euo pipefail

[ "$#" -eq 0 ] || {
  echo "::error::dispatch-browser-layout-suite.sh takes no argument. It was given: $*"
  exit 1
}
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"

project=chromium-layout
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
if [ -n "${RUNNER_TEMP:-}" ]; then
  work=$RUNNER_TEMP
  report=$RUNNER_TEMP/leg-report
else
  # A short directory of the target's own under /tmp, for the reason
  # dispatch-browser-alone-suite.sh gives: each stack's Postgres serves on a unix socket in the
  # run directory, whose path holds at most 107 bytes.
  work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
  report=${TEST_UNDECLARED_OUTPUTS_DIR:?the suite writes its report under TEST_UNDECLARED_OUTPUTS_DIR, which Bazel sets, unless RUNNER_TEMP reaches it}
fi
record=$work/dispatch-e2e-record
export TMPDIR="$work"
mkdir -p "$report/rows" "$record"
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true; [ -n "${RUNNER_TEMP:-}" ] || rm -rf -- "$work"' EXIT
# This image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's binaries
# provider, as on the alone legs.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
# The project owns these files in full and sets `retries: 0`. The file filter also lets
# harness-real-broker.ts see that this run reaches no broker-approval row, so no real broker
# starts. A command-line reporter replaces the configured reporters, so failure reporting is
# named here, as on the alone legs; the list reporter prints the row count the merge reads.
# The suite's own status is carried in a file, for the reason dispatch-browser-shard-suite.sh gives.
rm -f "$work/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium-layout \
      'e2e/(deep-layout|margin-ask-layout|shallow-layout)\.e2e\.ts$' --workers=4 \
      --output e2e/test-results/e2e_layout --reporter=list,blob,./e2e/failure-reporter.ts 2>&1 ||
    echo "$?" > "$work/suite-status"; } | tee "$work/playwright-log.txt"
status=0
[ ! -f "$work/suite-status" ] || status=$(cat "$work/suite-status")
kill "$sampler" 2>/dev/null || true
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/alone-$project.txt"
"$root/.github/scripts/dispatch-browser-samples.sh" report "$record" "$project"
# A target with directories of its own collects what its run left behind itself, as the nightly
# job's step after this one does, and keeps the record beside its report. Neither changes how
# the leg ends.
if [ -z "${RUNNER_TEMP:-}" ]; then
  "$root/.github/scripts/dispatch-browser-alone-record.sh" "$work" ||
    echo "dispatch-browser-layout-suite: the record of what the run left behind is incomplete"
  cp -R "$record" "$report/record" ||
    echo "dispatch-browser-layout-suite: could not keep the record beside the report"
fi
exit "$status"
