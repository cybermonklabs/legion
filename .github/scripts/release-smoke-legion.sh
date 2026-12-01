#!/usr/bin/env bash
# The smoke test of the linux/amd64 `legion` the release build wrote under out/: `legion version`
# must print two lines, the release and the commit, then the linked plugin pair; and `legion
# version --contracts` must match the contract-order stamp the build linked, line by line
# (.github/ci-notes/release.md#how-legion_build-stamps-the-contract-order says what each line
# holds). It fails on the first line that differs.
#
# No arguments. It reads four variables of the step's environment: $VERSION, the version this run
# releases, $PI_LEGION_VERSION and $PI_ENVOY_VERSION, the plugin pair the binary links, and
# $LEGION_CONTRACT_ORDER, the stamp the build linked, which the step's `env:` carries from the
# version, plugin_versions and contract_order steps; and $GITHUB_SHA, which the runner sets.
# `set -eo pipefail` and not -u, as GitHub runs an inline `run:` body (`bash --noprofile --norc
# -eo pipefail`), since this was that body.
#
# Run from the repository root, after .github/scripts/release-build-legion.sh:
#   .github/scripts/release-smoke-legion.sh
# CI runs it in release.yaml's legion_build job, at the step "Smoke test".
set -eo pipefail

version=$(out/legion-linux-amd64/legion version)
echo "$version"
lines=$(printf '%s\n' "$version" | wc -l)
test "$lines" -eq 2
test "$(printf '%s\n' "$version" | sed -n '1p')" = "legion v$VERSION commit $GITHUB_SHA"
test "$(printf '%s\n' "$version" | sed -n '2p')" = "plugins @sjawhar/pi-legion $PI_LEGION_VERSION @sjawhar/pi-envoy $PI_ENVOY_VERSION"
contracts=$(out/legion-linux-amd64/legion version --contracts)
echo "$contracts"
last=$(jq -e max packages/contracts/fixtures/daemon-api/released-contracts.json)
want=$(printf '%s\n' "$LEGION_CONTRACT_ORDER" | awk -F, -v l="$last" 'sub(/^v1:/, "") { print "contract", l + NF; print "order stamped"; for (k = 1; k <= NF; k++) print $k, l + k }')
test "$(printf '%s\n' "$contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$want"
