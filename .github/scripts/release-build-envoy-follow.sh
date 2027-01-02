#!/usr/bin/env bash
set -euo pipefail

tag=${TAG:?release tag}
commit=$(git rev-parse HEAD)
version=github.com/sjawhar/envoy/internal/buildversion
out=$PWD/envoy-follow-assets
cd packages/envoy
mkdir -p "$out"
for arch in $(jq -r '.envoy[]' ../../.github/go-release-targets.json); do
  dir="out/envoy-follow-$arch"
  mkdir -p "$dir"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false \
    -ldflags "-X $version.tag=$tag -X $version.commit=$commit" -o "$dir/envoy-follow" ./cmd/envoy-follow
  for carried in "tag=$tag" "commit=$commit"; do
    go version -m "$dir/envoy-follow" | grep -F -- "buildversion.$carried" >/dev/null \
      || { echo "::error::$dir/envoy-follow was not built with buildversion.$carried"; exit 1; }
  done
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" ../../scripts/go-third-party-notices.sh "$dir/THIRD_PARTY_NOTICES" ./cmd/envoy-follow
  tar czf "$out/envoy-follow-$arch.tar.gz" -C "$dir" envoy-follow THIRD_PARTY_NOTICES
done
