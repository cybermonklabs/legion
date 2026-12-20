#!/usr/bin/env bash
# The legs' blob reports joined into the one report of the run: an HTML report for a person, a
# JSON report for the readings that follow and for packages/dispatch/e2e/tools/check-slow-rows.ts,
# and the list reporter's lines in the step's own log.
#
# Who runs it: the step "Merge the legs' blob reports into one report" of
# .github/workflows/dispatch-browser.yaml's merge job;
# .github/ci-notes/dispatch-browser.md#what-the-merged-reports-three-outputs-are-for says why that
# report is the source check-slow-rows.ts reads. It takes no argument. It reads the directory the
# step before it wrote, $RUNNER_TEMP/selected-blobs/blob-report, which holds one attempt per leg,
# and writes $RUNNER_TEMP/report-html and $RUNNER_TEMP/report.json: the upload step reads both, and
# readings one, two and four and the verdict step read the JSON report.
# The runner sets $RUNNER_TEMP for every step.
#
# The step keeps its working directory, packages/dispatch, which is the package whose Playwright
# `bunx` runs below.
#
# Run from packages/dispatch, with $RUNNER_TEMP set:
#   ../../.github/scripts/dispatch-browser-merge-reports.sh
# CI runs it in dispatch-browser.yaml's merge job, at the step "Merge the legs' blob reports into
# one report".
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

blobs="$RUNNER_TEMP/selected-blobs/blob-report"
if [ ! -d "$blobs" ] || [ -z "$(ls -A "$blobs" 2>/dev/null)" ]; then
  { printf '%s' 'no leg uploaded a blob report, so there is nothing to merge;' \
    ' the reading below names the legs that owed one' | ci_log_command error || exit "$?"; }
  exit 1
fi
export PLAYWRIGHT_HTML_OUTPUT_DIR="$RUNNER_TEMP/report-html"
export PLAYWRIGHT_HTML_OPEN=never
export PLAYWRIGHT_JSON_OUTPUT_NAME="$RUNNER_TEMP/report.json"
status=0
ci_log_guard bunx playwright merge-reports --reporter=html,json,list "$blobs" || status=$?
# `merge-reports` exits 1 on a report holding a failed row as much as on a blob it
# could not read, so the exit alone does not say which happened. A failed row is the
# readings' and the verdict step's to report, by leg and by name, so this step fails
# only where no report was written at all - the one case that leaves them nothing to
# read.
if [ ! -f "$RUNNER_TEMP/report.json" ]; then
  { printf '%s' "merge-reports wrote no JSON report (it exited $status), so the legs'" \
    ' blob reports could not be joined' | ci_log_command error || exit "$?"; }
  exit 1
fi
