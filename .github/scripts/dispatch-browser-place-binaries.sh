#!/usr/bin/env bash
# Puts the binaries of the read that completed where the browser suite runs them, for the jobs of
# .github/workflows/dispatch-browser.yaml that run the binaries job's static builds.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-place-binaries.sh <outcome of the first read>
#
# The step "Place the binaries of the attempt that completed" of the shard and alone jobs runs it
# from the repository's root, after the job's two reads of `<job>-binaries`: the first,
# actions/download-artifact into packages/envoy/out/dispatch-e2e-binaries-1, and, where that one
# did not succeed, the second, .github/scripts/dispatch-browser-fetch-artifact.sh into
# packages/envoy/out/dispatch-e2e-binaries-2. Its argument is the first read's outcome,
# `${{ steps.binaries.outcome }}`: `success` places the first read's directory, and any other value
# the second's. It copies that directory's files into packages/envoy/out/dispatch-e2e-broker,
# which DISPATCH_E2E_BROKER_BIN_DIR names, and leaves their mode to the job's next step
# (.github/ci-notes/dispatch-browser.md#binaries-placement).
#
# It is a script so that the two jobs share one body and the workflow file stays under the byte
# limit .github/scripts/check-workflow-files.sh holds it to (.github/ci-notes/README.md).
#
# Run from the repository's root: .github/scripts/dispatch-browser-place-binaries.sh success
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "::error::dispatch-browser-place-binaries.sh takes the first read's outcome, and was" \
    "given $# argument(s): .github/scripts/dispatch-browser-place-binaries.sh <outcome>"
  exit 1
fi
attempt=2
[ "$1" != success ] || attempt=1
mkdir -p packages/envoy/out/dispatch-e2e-broker
cp -R "packages/envoy/out/dispatch-e2e-binaries-$attempt/." packages/envoy/out/dispatch-e2e-broker/
