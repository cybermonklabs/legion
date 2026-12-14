#!/usr/bin/env bash
# The legs' blob reports joined into the one report of the run: an HTML report for a person, a
# JSON report for the readings that follow and for packages/dispatch/e2e/tools/report-gate.ts,
# and the list reporter's lines in the step's own log.
#
# Who runs it: the step "Merge the legs' blob reports into one report" of
# .github/workflows/dispatch-browser.yaml's merge job;
# .github/ci-notes/dispatch-browser.md#what-the-merged-reports-three-outputs-are-for explains
# the outputs and the gate. It takes no argument. It reads the directory the
# step before it wrote, $RUNNER_TEMP/selected-blobs/blob-report, which holds one attempt per leg,
# and writes $RUNNER_TEMP/report-html and $RUNNER_TEMP/report.json: the upload step reads both, and
# readings one, two and four and the verdict step read the JSON report.
# The runner sets $RUNNER_TEMP for every step.
#
# After writing the JSON report, it asks edited-migrations-base.sh for the base of the gate's
# only-shrink check. A manual run of main with no MIGRATION_BASE gets exit 2 and runs the gate
# without --base; any other failure to find the base fails this step. Otherwise this step exits
# with the gate's status.
#
# The step keeps its working directory, packages/dispatch, which is the package whose Playwright
# `bunx` runs below.
#
# Run from packages/dispatch, with $RUNNER_TEMP set:
#   ../../.github/scripts/dispatch-browser-merge-reports.sh
# CI runs it in dispatch-browser.yaml's merge job, at the step "Merge the legs' blob reports into
# one report".
set -euo pipefail

blobs="$RUNNER_TEMP/selected-blobs/blob-report"
if [ ! -d "$blobs" ] || [ -z "$(ls -A "$blobs" 2>/dev/null)" ]; then
  echo "::error::no leg uploaded a blob report, so there is nothing to merge;" \
    "the reading below names the legs that owed one"
  exit 1
fi
export PLAYWRIGHT_HTML_OUTPUT_DIR="$RUNNER_TEMP/report-html"
export PLAYWRIGHT_HTML_OPEN=never
export PLAYWRIGHT_JSON_OUTPUT_NAME="$RUNNER_TEMP/report.json"
status=0
bunx playwright merge-reports -c e2e/merge.config.ts --reporter=html,json,list "$blobs" || status=$?
# Playwright's merge exits nonzero for a merge or reporter error, not for failed rows in the
# blobs. The readings and verdict step report those rows using the JSON report.
if [ ! -f "$RUNNER_TEMP/report.json" ]; then
  echo "::error::merge-reports wrote no JSON report (it exited $status), so the legs'" \
    "blob reports could not be joined"
  exit 1
fi

base_status=0
base=$(../../.github/scripts/edited-migrations-base.sh) || base_status=$?
base_args=()
case "$base_status:${GITHUB_EVENT_NAME:-}:${GITHUB_REF:-}:${MIGRATION_BASE:-}" in
  0:*) base_args=(--base "$base") ;;
  2:workflow_dispatch:refs/heads/main:) ;;
  *) exit "$base_status" ;;
esac
exec bun e2e/tools/report-gate.ts "$RUNNER_TEMP/report.json" "${base_args[@]}"
