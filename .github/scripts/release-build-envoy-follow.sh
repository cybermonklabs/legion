#!/usr/bin/env bash
set -euo pipefail

tag=${TAG:?release tag}
out=$PWD/envoy-follow-assets
cd packages/envoy
mkdir -p "$out"
for arch in $(jq -r '.envoy[]' ../../.github/go-release-targets.json); do
  dir="out/envoy-follow-$arch"
  mkdir -p "$dir"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false \
    -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.tag=$tag" -o "$dir/envoy-follow" ./cmd/envoy-follow
  go version -m "$dir/envoy-follow" | grep -F -- "buildversion.tag=$tag" >/dev/null \
    || { echo "::error::$dir/envoy-follow was not built with buildversion.tag=$tag"; exit 1; }
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" ../../scripts/go-third-party-notices.sh "$dir/THIRD_PARTY_NOTICES" ./cmd/envoy-follow
  tar czf "$out/envoy-follow-$arch.tar.gz" -C "$dir" envoy-follow THIRD_PARTY_NOTICES
done
