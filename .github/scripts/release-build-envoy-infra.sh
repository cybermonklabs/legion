#!/usr/bin/env bash
set -euo pipefail

version=${VERSION:?release version}
workspace=${GITHUB_WORKSPACE:?checkout path}
# Pulumi fills in the literal ${VERSION} in this URL when it downloads the plugin.
plugin_url=$(.github/scripts/repo-paths.sh plugin_download_url)
stamp=packages/envoy/scripts/nats-server-stamp.sh
mapfile -t plugin_flags < <("$stamp" "-X main.version=$version -X 'github.com/sjawhar/envoy/infra/provider.downloadURL=$plugin_url'")
mapfile -t cli_flags < <("$stamp" "-X main.version=$version")
mkdir -p out assets
for target in $(jq -r '.["envoy-infra"][]' .github/envoy-infra-targets.json); do
  os=${target%/*}
  arch=${target#*/}
  dir="out/$os-$arch"
  mkdir -p "$dir"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go -C packages/envoy/infra build -trimpath "${plugin_flags[@]}" \
    -o "$workspace/$dir/pulumi-resource-envoy-infra" ./cmd/pulumi-resource-envoy-infra
  (cd packages/envoy/infra && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    ../../../scripts/go-third-party-notices.sh "$workspace/$dir/THIRD_PARTY_NOTICES" \
    ./cmd/pulumi-resource-envoy-infra)
  tar czf "assets/pulumi-resource-envoy-infra-v$version-$os-$arch.tar.gz" -C "$dir" \
    pulumi-resource-envoy-infra THIRD_PARTY_NOTICES

  # Mise strips the CLI archive's top directory. Pulumi expects the plugin at its archive root.
  cli="envoy-infra-$os-$arch"
  mkdir -p "out/$cli"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go -C packages/envoy/infra build -trimpath "${cli_flags[@]}" \
    -o "$workspace/out/$cli/envoy-infra" ./cmd/envoy-infra
  (cd packages/envoy/infra && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    ../../../scripts/go-third-party-notices.sh "$workspace/out/$cli/THIRD_PARTY_NOTICES" \
    ./cmd/envoy-infra)
  tar czf "assets/$cli.tar.gz" -C out "$cli/envoy-infra" "$cli/THIRD_PARTY_NOTICES"
done

# Pulumi treats an unqualified path as a package name.
schema=$(pulumi package get-schema "$workspace/out/linux-amd64/pulumi-resource-envoy-infra")
jq '{name, version, pluginDownloadURL}' <<<"$schema"
# shellcheck disable=SC2016
jq -e --arg v "$version" --arg url "$plugin_url" \
  '.version == $v and .pluginDownloadURL == $url' <<<"$schema"
cli_version=$(out/envoy-infra-linux-amd64/envoy-infra --version)
echo "envoy-infra --version: $cli_version"
test "$cli_version" = "$version"
