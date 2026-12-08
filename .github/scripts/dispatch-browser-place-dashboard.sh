#!/usr/bin/env bash
# Place the dashboard download selected by the workflow's unchanged outcome expression.
# Run from the checkout root with the attempt number (1 or 2); keep the served directory absent
# until the completed download can be moved whole.
# why: .github/ci-notes/dispatch-browser.md#what-a-job-that-runs-rows-downloads-in-place-of-a-dashboard-build
set -e

from=packages/dispatch/out/dispatch-e2e-dashboard-$1
if [ -e packages/dispatch/web/dist ]; then
  echo "::error::packages/dispatch/web/dist exists before $from is placed there"
  exit 1
fi
mv "$from" packages/dispatch/web/dist
