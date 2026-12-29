#!/usr/bin/env bash
set -euo pipefail

tag=${TAG:?release tag}
cd packages/envoy
mkdir -p ../../agent-secrets-assets
for arch in $(jq -r '.envoy[]' ../../.github/go-release-targets.json); do
  mkdir -p "out/$arch/agent-secrets/bin"
  for entry in agent-secrets=cipher agent-secrets-helper=cipher-helper; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false \
      -ldflags "-X github.com/cybermonklabs/legion/packages/envoy/internal/buildversion.tag=$tag" \
      -o "out/$arch/agent-secrets/bin/${entry%%=*}" "./cmd/${entry#*=}"
  done
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" ../../scripts/go-third-party-notices.sh \
    "out/$arch/agent-secrets/THIRD_PARTY_NOTICES" ./cmd/cipher ./cmd/cipher-helper
  tar czf "../../agent-secrets-assets/agent-secrets-$arch.tar.gz" -C "out/$arch" agent-secrets
done
for target in $(jq -r '.["agent-secrets-client"][]' ../../.github/agent-secrets-client-targets.json); do
  os=${target%/*}
  arch=${target#*/}
  dir="out/$os-$arch"
  mkdir -p "$dir/agent-secrets/bin"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -buildvcs=false \
    -ldflags "-X github.com/cybermonklabs/legion/packages/envoy/internal/buildversion.tag=$tag" \
    -o "$dir/agent-secrets/bin/agent-secrets" ./cmd/cipher
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" ../../scripts/go-third-party-notices.sh \
    "$dir/agent-secrets/THIRD_PARTY_NOTICES" ./cmd/cipher
  tar czf "../../agent-secrets-assets/agent-secrets-$os-$arch.tar.gz" -C "$dir" agent-secrets
done

# Only the Linux amd64 binary runs here. Go can read the build stamp on every target.
test "$(out/amd64/agent-secrets/bin/agent-secrets --version)" = "agent-secrets $tag"
for bin in out/*/agent-secrets/bin/*; do
  go version -m "$bin" | grep -F -- "buildversion.tag=$tag" >/dev/null \
    || { echo "::error::$bin was not built with buildversion.tag=$tag"; exit 1; }
done
