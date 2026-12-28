#!/usr/bin/env bash
# The smoke test of the linux/amd64 `legion` and `legiond` the release build wrote: `legion version`
# names this release's version, the commit the run builds and the plugin pair the binary links, on
# exactly two lines, `legiond version` prints the same two lines under its own name, and each
# binary's `version --contracts` reports the contract order the build stamped: the highest released
# contract's number plus the stamp's entry count, `order stamped`, and each entry's slug with the
# number the stamp gives it. An archive built without the stamp reports `order id`, and fails.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-smoke-legion.sh
#
# No arguments. It reads five variables of the step's environment: $VERSION, the version this run
# releases, $PI_LEGION_VERSION and $PI_ENVOY_VERSION, the plugin pair the binary links (carried
# from plan_and_reserve's plan output), with $PI_DISPATCH_VERSION when the binary links a pi-dispatch
# beside them, $LEGION_CONTRACT_ORDER, the stamp of this commit's
# contract entries in main's merge order (scripts/daemon-contract-order.sh --stamp, carried from
# the contract_order step), and $GITHUB_SHA, which the runner sets. It runs
# out/legion-linux-amd64/legion and out/legion-linux-amd64/legiond, which release-build-legion.sh
# wrote, and reads packages/contracts/fixtures/daemon-api/released-contracts.json, each named by its
# path from the repository root, so that is the working directory.
#
# Run from the repository root:
#   VERSION=<version> PI_LEGION_VERSION=<version> PI_ENVOY_VERSION=<version> \
#     LEGION_CONTRACT_ORDER=<stamp> GITHUB_SHA=<commit> .github/scripts/release-smoke-legion.sh
# CI runs it in release.yaml's legion_build job, at the step "Smoke test".
set -euo pipefail

version=$(out/legion-linux-amd64/legion version)
echo "$version"
lines=$(printf '%s\n' "$version" | wc -l)
test "$lines" -eq 2
test "$(printf '%s\n' "$version" | sed -n '1p')" = "legion v$VERSION commit $GITHUB_SHA"
plugins="plugins @sjawhar/pi-legion $PI_LEGION_VERSION @sjawhar/pi-envoy $PI_ENVOY_VERSION"
[ -z "${PI_DISPATCH_VERSION:-}" ] || plugins="$plugins @sjawhar/pi-dispatch $PI_DISPATCH_VERSION"
test "$(printf '%s\n' "$version" | sed -n '2p')" = "$plugins"
daemon_version=$(out/legion-linux-amd64/legiond version)
echo "$daemon_version"
test "$daemon_version" = "legiond${version#legion}"
last=$(jq -e max packages/contracts/fixtures/daemon-api/released-contracts.json)
want=$(printf '%s\n' "$LEGION_CONTRACT_ORDER" | awk -F, -v l="$last" 'sub(/^v1:/, "") { print "contract", l + NF; print "order stamped"; for (k = 1; k <= NF; k++) print $k, l + k }')
for binary in legion legiond; do
  contracts=$(out/legion-linux-amd64/$binary version --contracts)
  echo "$contracts"
  test "$(printf '%s\n' "$contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$want"
done
