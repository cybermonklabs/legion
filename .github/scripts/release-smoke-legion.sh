#!/usr/bin/env bash
# release.yaml's legion_build smoke, run from the repository root with the build step's version stamps.
set -eo pipefail

version=$(out/legion-linux-amd64/legion version)
echo "$version"
lines=$(printf '%s\n' "$version" | wc -l)
test "$lines" -eq 2
# shellcheck disable=SC2153 # VERSION is the build step's environment stamp, not its printed version.
test "$(printf '%s\n' "$version" | sed -n '1p')" = "legion v$VERSION commit $GITHUB_SHA"
test "$(printf '%s\n' "$version" | sed -n '2p')" = "plugins @sjawhar/pi-legion $PI_LEGION_VERSION @sjawhar/pi-envoy $PI_ENVOY_VERSION"
contracts=$(out/legion-linux-amd64/legion version --contracts)
echo "$contracts"
last=$(jq -e max packages/contracts/fixtures/daemon-api/released-contracts.json)
want=$(printf '%s\n' "$LEGION_CONTRACT_ORDER" | awk -F, -v l="$last" 'sub(/^v1:/, "") { print "contract", l + NF; print "order stamped"; for (k = 1; k <= NF; k++) print $k, l + k }')
test "$(printf '%s\n' "$contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$want"
