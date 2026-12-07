#!/usr/bin/env bash
# Places the Go binaries that the shard or alone job of .github/workflows/dispatch-browser.yaml
# downloaded at packages/envoy/out/dispatch-e2e-broker, where the harness runs them. Each job
# reads them twice at most: actions/download-artifact into
# packages/envoy/out/dispatch-e2e-binaries-1 and, when that read did not complete,
# .github/scripts/dispatch-browser-fetch-artifact.sh into dispatch-e2e-binaries-2 beside it
# (.github/ci-notes/dispatch-browser.md#what-the-shard-job-places-and-what-its-budget-leaves-for-it).
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-place-binaries.sh <outcome>
#
# <outcome> is the first read's `${{ steps.binaries.outcome }}`: `success` places that read's
# files, and any other value the second read's. Run from the root of the checkout, as each job's
# step runs it.
set -euo pipefail

FIRST=$1
attempt=1
[ "$FIRST" = success ] || attempt=2
mkdir -p packages/envoy/out/dispatch-e2e-broker
cp -R "packages/envoy/out/dispatch-e2e-binaries-$attempt/." packages/envoy/out/dispatch-e2e-broker/
