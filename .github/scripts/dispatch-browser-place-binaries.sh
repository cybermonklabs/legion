#!/usr/bin/env bash
# The shard and alone jobs run this from the checkout root with FIRST set to the first
# download step's outcome. Copy only the completed attempt.
# why: .github/ci-notes/dispatch-browser.md#what-the-shard-job-places-and-what-its-budget-leaves-for-it
set -e

attempt=1
[ "$FIRST" = success ] || attempt=2
mkdir -p packages/envoy/out/dispatch-e2e-broker
cp -R "packages/envoy/out/dispatch-e2e-binaries-$attempt/." packages/envoy/out/dispatch-e2e-broker/
