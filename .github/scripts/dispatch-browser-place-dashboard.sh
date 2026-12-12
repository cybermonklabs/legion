#!/usr/bin/env bash
# Puts the dashboard of the read that completed where the browser suite serves it, for every job of
# .github/workflows/dispatch-browser.yaml that serves the dashboard job's build.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-place-dashboard.sh <outcome of the first read>
#
# The step "Place the dashboard of the attempt that completed" of the shard, alone, two-process,
# verified GitHub, embedder, ask-card and visual jobs runs it from the repository's root, after the
# job's two reads of `<job>-dashboard`: the first, actions/download-artifact into
# packages/dispatch/out/dispatch-e2e-dashboard-1, and, where that one did not succeed, the second,
# .github/scripts/dispatch-browser-fetch-artifact.sh into packages/dispatch/out/dispatch-e2e-dashboard-2.
# Its argument is the first read's outcome, `${{ steps.dashboard.outcome }}`: `success` places the
# first read's directory, and any other value the second's. It moves that directory whole to
# packages/dispatch/web/dist, the dist e2e/run-server.sh serves (DISPATCH_WEB_DIST), and refuses a
# web/dist that is already there, which a checkout never holds, rather than mix two builds.
# .github/ci-notes/dispatch-browser.md#dashboard-downloads says why the reads land outside web/dist.
#
# It is a script so that the seven jobs share one body and the workflow file stays under the
# byte limit .github/scripts/check-workflow-files.sh holds it to (.github/ci-notes/README.md).
#
# Run from the repository's root: .github/scripts/dispatch-browser-place-dashboard.sh success
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "::error::dispatch-browser-place-dashboard.sh takes the first read's outcome, and was" \
    "given $# argument(s): .github/scripts/dispatch-browser-place-dashboard.sh <outcome>"
  exit 1
fi
attempt=2
[ "$1" != success ] || attempt=1
from=packages/dispatch/out/dispatch-e2e-dashboard-$attempt
if [ -e packages/dispatch/web/dist ]; then
  echo "::error::packages/dispatch/web/dist exists before $from is placed there"
  exit 1
fi
mv "$from" packages/dispatch/web/dist
