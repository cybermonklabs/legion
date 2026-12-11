#!/usr/bin/env bash
# Places the binaries of the download attempt that completed in packages/envoy/out/dispatch-e2e-broker,
# where the suite's scripts run them: the first attempt's directory
# (packages/envoy/out/dispatch-e2e-binaries-1) when FIRST, that attempt's outcome, is success, and
# the second's (dispatch-e2e-binaries-2) otherwise.
#
# Who runs it: the step "Place the binaries of the attempt that completed" of the shard and alone
# jobs of .github/workflows/dispatch-browser.yaml, one script for both jobs' identical step;
# .github/ci-notes/dispatch-browser.md#binaries-placement holds what the step costs.
#
# Run from the repository root, with FIRST set to the first download's outcome:
#   FIRST=success .github/scripts/dispatch-browser-place-binaries.sh
set -euo pipefail

attempt=1
[ "${FIRST:-}" = success ] || attempt=2
mkdir -p packages/envoy/out/dispatch-e2e-broker
cp -R "packages/envoy/out/dispatch-e2e-binaries-$attempt/." packages/envoy/out/dispatch-e2e-broker/
