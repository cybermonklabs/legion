#!/usr/bin/env bash
# The smoke test of the linux/amd64 `legion` and `legiond` the release build wrote: `legion version`
# names this release's version and the commit the run builds on one line, `legiond version` prints
# the same line under its own name, and each binary's `version --contracts` reports the contract
# order the build stamped: the highest released contract's number plus the stamp's entry count,
# `order stamped`, and each entry's slug with the number the stamp gives it. An archive built
# without the stamp reports `order id`, and fails.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-smoke-legion.sh
#
# No arguments. It reads three variables of the step's environment: $VERSION, the version this run
# releases, $LEGION_CONTRACT_ORDER, the stamp of this commit's contract entries in main's merge
# order (scripts/daemon-contract-order.sh --stamp, which the plan job runs, carried in
# plan_and_reserve's plan output), and $GITHUB_SHA, which the runner sets. It runs
# out/legion-linux-amd64/legion and out/legion-linux-amd64/legiond, which release-build-legion.sh
# wrote, and reads packages/contracts/fixtures/daemon-api/released-contracts.json, each named by its
# path from the repository root, so that is the working directory.
#
# Run from the repository root:
#   VERSION=<version> LEGION_CONTRACT_ORDER=<stamp> GITHUB_SHA=<commit> \
#     .github/scripts/release-smoke-legion.sh
# CI runs it in release.yaml's legion_build job, at the step "Smoke test".
set -euo pipefail

version=$(out/legion-linux-amd64/legion version)
echo "$version"
test "$version" = "legion v$VERSION commit $GITHUB_SHA"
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
