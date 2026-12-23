#!/usr/bin/env bash
# Run a single stub project with the declared app and retain its browser results.
set -euo pipefail

dist=${1:?expected web dist runfiles path}
project=${2:?expected stub project}
shift 2
(( $# > 0 )) || { echo 'stub-browser-run: expected at least one spec' >&2; exit 2; }

out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}
export DISPATCH_E2E_WEB_DIST="${TEST_SRCDIR:?}/$dist"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
mkdir -p "$out/rows"
status=0
bunx playwright test --config=e2e/playwright.config.ts --project="$project" --workers=1 \
  --output="$out/test-results" "$@" |& tee "$out/playwright.log" || status=$?
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$out/playwright.log" > "$out/rows/alone-$project.txt"
if ((status != 0)); then exit "$status"; fi
[[ $(cat "$out/rows/alone-$project.txt") =~ ^[1-9][0-9]*$ ]]
