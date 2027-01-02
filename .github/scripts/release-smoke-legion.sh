#!/usr/bin/env bash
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
