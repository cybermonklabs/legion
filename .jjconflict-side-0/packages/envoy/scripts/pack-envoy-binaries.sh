#!/usr/bin/env bash
set -euo pipefail

out=${1:?usage: scripts/pack-envoy-binaries.sh <out>}
: "${TEST_SRCDIR:?pack-envoy-binaries needs the Bazel listener runfiles}"
archs=$(jq -r '.envoy[]' ../../.github/go-release-targets.json)
[ -n "$archs" ] || {
  echo "::error::.github/go-release-targets.json lists no envoy target"
  exit 1
}
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for arch in $archs; do
  dir="$work/envoy-$arch"
  mkdir -p "$dir"
  var="ENVOY_PACK_LISTENER_${arch^^}"
  if [[ -z ${!var:-} ]]; then
    echo "::error::No declared listener binary for $arch"
    exit 1
  fi
  cp -- "$TEST_SRCDIR/${!var}" "$dir/envoy-listener"
  GOOS=linux GOARCH=$arch ../../scripts/go-third-party-notices.sh "$dir/THIRD_PARTY_NOTICES" ./cmd/listener
  tar czf "$out/legion-envoy-$arch.tar.gz" -C "$dir" envoy-listener THIRD_PARTY_NOTICES
  tar tzvf "$out/legion-envoy-$arch.tar.gz"
done
