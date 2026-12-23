#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-alone-suite.sh takes this leg's Playwright project and, for" \
    "the layout target, its worker count:" \
    ".github/scripts/dispatch-browser-alone-suite.sh <project> [<workers>]. It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || [ "$#" -eq 2 ] || usage "$@"
project=$1
workers=${2:-1}
[[ $workers =~ ^[1-9][0-9]*$ ]] || usage "$@"
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
target="e2e_${project//-/_}"
if [ -n "${RUNNER_TEMP:-}" ]; then
  work=$RUNNER_TEMP
  report=$RUNNER_TEMP/leg-report
else
  work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
  report=${TEST_UNDECLARED_OUTPUTS_DIR:?the suite writes its report under TEST_UNDECLARED_OUTPUTS_DIR, which Bazel sets, unless RUNNER_TEMP reaches it}
fi
record=$work/dispatch-e2e-record
export TMPDIR="$work"
mkdir -p "$report/rows" "$record"
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true; [ -n "${RUNNER_TEMP:-}" ] || rm -rf -- "$work"' EXIT
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
reporters=list,blob,./e2e/failure-reporter.ts
junit_env=()
if [ -n "${XML_OUTPUT_FILE:-}" ]; then
  reporters+=,junit
  junit_env=(PLAYWRIGHT_JUNIT_OUTPUT_FILE="$XML_OUTPUT_FILE" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1)
fi
rm -f "$work/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" env "${junit_env[@]}" bunx playwright test --config e2e/playwright.config.ts --project="$project" --workers="$workers" --output "e2e/test-results/$target" --reporter="$reporters" 2>&1 ||
    echo "$?" > "$work/suite-status"; } | tee "$work/playwright-log.txt"
status=0
[ ! -f "$work/suite-status" ] || status=$(cat "$work/suite-status")
kill "$sampler" 2>/dev/null || true
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/alone-$project.txt"
"$root/.github/scripts/dispatch-browser-samples.sh" report "$record" "$project"
if [ -z "${RUNNER_TEMP:-}" ]; then
  "$root/.github/scripts/dispatch-browser-alone-record.sh" "$work" ||
    echo "dispatch-browser-alone-suite: the record of what the run left behind is incomplete"
  cp -R "$record" "$report/record" ||
    echo "dispatch-browser-alone-suite: could not keep the record beside the report"
fi
exit "$status"
