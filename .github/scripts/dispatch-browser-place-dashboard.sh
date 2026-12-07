#!/usr/bin/env bash
# Places the primary dashboard that a job of .github/workflows/dispatch-browser.yaml downloaded at
# packages/dispatch/web/dist, where the harness serves it. Each job that serves the dashboard reads
# it twice at most: actions/download-artifact into packages/dispatch/out/dispatch-e2e-dashboard-1,
# and, when that read did not complete, .github/scripts/dispatch-browser-fetch-artifact.sh into
# dispatch-e2e-dashboard-2 beside it
# (.github/ci-notes/dispatch-browser.md#what-a-job-that-runs-rows-downloads-in-place-of-a-dashboard-build).
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-place-dashboard.sh <outcome>
#
# <outcome> is the first read's `${{ steps.dashboard.outcome }}`: `success` places that read's
# directory, and any other value the second read's. A packages/dispatch/web/dist that is already
# there is refused, so no file of another build mixes with the one placed.
# Run from the root of the checkout, as each job's step runs it.
set -euo pipefail

FIRST=$1
attempt=1
[ "$FIRST" = success ] || attempt=2
from=packages/dispatch/out/dispatch-e2e-dashboard-$attempt
if [ -e packages/dispatch/web/dist ]; then
  echo "::error::packages/dispatch/web/dist exists before $from is placed there"
  exit 1
fi
mv "$from" packages/dispatch/web/dist
