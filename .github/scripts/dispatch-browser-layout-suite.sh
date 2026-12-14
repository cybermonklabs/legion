#!/usr/bin/env bash
# One leg of the full lane's layout job: the Playwright run of this leg's part of the layout rows
# (the `stub-layout` project, packages/dispatch/e2e/layout-rule.stub.e2e.ts) one row at a time,
# the row count and the two row lists the merge job reads, and the memory and CPU sampler this
# leg starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-layout-suite.sh <part> <parts>
#
# <part> is this leg's number out of the job's legs, the layout job's `${{ matrix.part }}`: it is
# the `--shard` numerator below, and it names the blob report this leg writes, the row count file
# and the row lists beside it and the title of the sampler's readings. <parts> is how many legs
# the layout job runs: the `--shard` denominator. The layout job's matrix and
# `packages/dispatch/BUILD.bazel#_LAYOUT_PARTS` both write it and must agree, and this argument is
# how it reaches Playwright. Both are arguments that the layout targets beside
# `packages/dispatch/BUILD.bazel#_LAYOUT_PARTS` pass, rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives. Why these rows have a job of their own: .github/ci-notes/dispatch-browser.md#layout-legs.
#
# The step keeps its own `timeout-minutes` and its working directory, packages/dispatch, which
# is the root the Playwright config path and the reporter paths below are read from.
#
# It reads two variables the runner sets for every step: $RUNNER_TEMP, under which this leg's
# reports and record are written, and $GITHUB_WORKSPACE, the checkout the sampler is read from.
#
# Run from packages/dispatch, with $RUNNER_TEMP and $GITHUB_WORKSPACE set:
#   ../../.github/scripts/dispatch-browser-layout-suite.sh 1 3
# CI runs it in dispatch-browser.yaml's layout job, at the step "Browser-test the layout rows
# (part ${{ matrix.part }} of ${{ strategy.job-total }})".
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-layout-suite.sh takes this leg's part number and the job's" \
    "part count, whole numbers with the first at most the second:" \
    ".github/scripts/dispatch-browser-layout-suite.sh <part> <parts>. It was given: $*"
  exit 1
}

[ "$#" -eq 2 ] || usage "$@"
part=$1
parts=$2
if ! [[ "$part" =~ ^[1-9][0-9]*$ && "$parts" =~ ^[1-9][0-9]*$ ]] || [ "$part" -gt "$parts" ]; then
  usage "$@"
fi

# One directory per artifact, as the shard job sorts its own and for the same reason: only the
# first line of a multi-line `path:` is translated into the container's own filesystem.
mkdir -p "$RUNNER_TEMP/leg-report/rows" "$RUNNER_TEMP/dispatch-e2e-record"
"$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true' EXIT
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$RUNNER_TEMP/leg-report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-layout-$part.zip"
# e2e/shard-reporter.ts writes layout-<part>.selection.jsonl and layout-<part>.ran.jsonl here. The
# merge job holds the layout legs' lists against each other apart from the shard legs': the two
# groups read different selections.
export DISPATCH_E2E_LEG_ROWS_DIR="$RUNNER_TEMP/leg-report/rows"
export DISPATCH_E2E_LEG_NAME="layout-$part"
# The one project, written once here; e2e/__tests__/pull-request-lane.test.ts reads it to hold
# the full lane, the shard arm's projects and this one, to every row of the pull-request lane.
# A run of it alone starts no stack (`onlyStub`, e2e/global-setup.ts), only the static server
# over web/dist that the config starts for a stubbed run.
projects="--project=stub-layout"
# `--workers=1` because the project caps its rows at one worker
# (`packages/dispatch/e2e/playwright.config.ts#workers: 1`) and a second would only wait. `./e2e/shard-reporter.ts` makes
# `--shard=$part/$parts` this leg's share of the rows' measured time (e2e/shard-weights.json)
# rather than of their count, and `./e2e/failure-reporter.ts` records how the rows ended: a
# `--reporter` on the command line replaces the config's list, as dispatch-browser-shard-suite.sh
# says. The suite's status is carried in a file for the reason that script gives.
rm -f "$RUNNER_TEMP/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" bunx playwright test --config e2e/playwright.config.ts "$projects" --shard="$part/$parts" --workers=1 \
    --reporter=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts 2>&1 ||
    echo "$?" > "$RUNNER_TEMP/suite-status"; } | tee "$RUNNER_TEMP/playwright-log.txt"
status=0
[ ! -f "$RUNNER_TEMP/suite-status" ] || status=$(cat "$RUNNER_TEMP/suite-status")
kill "$sampler" 2>/dev/null || true
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$RUNNER_TEMP/playwright-log.txt" |
  tail -n 1 > "$RUNNER_TEMP/leg-report/rows/layout-$part.txt"
"$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "layout $part"
exit "$status"
