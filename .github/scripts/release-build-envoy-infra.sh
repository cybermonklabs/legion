#!/usr/bin/env bash
set -euo pipefail

# Builds the two archives of one target of .github/envoy-infra-targets.json. The release runs one
# job for each target. The linux/amd64 job also smoke-tests the plugin's schema and the CLI version.
target=${1:?target, os/arch}
version=${VERSION:?release version}
workspace=${GITHUB_WORKSPACE:?checkout path}
jq -e --arg target "$target" '.["envoy-infra"] | index($target)' .github/envoy-infra-targets.json >/dev/null ||
  { echo "::error::$target is not a target of .github/envoy-infra-targets.json" >&2; exit 1; }
# Pulumi fills in the literal ${VERSION} in this URL when it downloads the plugin.
plugin_url=$(.github/scripts/repo-paths.sh plugin_download_url)
stamp=packages/envoy/scripts/nats-server-stamp.sh
version_flags="-X main.version=$version"
mapfile -t cli_flags < <("$stamp" "$version_flags")
mapfile -t plugin_flags < <("$stamp" "$version_flags -X 'github.com/sjawhar/envoy/infra/provider.downloadURL=$plugin_url'")

time_phase() {
  local phase=$1
  shift
  local TIMEFORMAT="$phase: elapsed=%R s user=%U s system=%S s"
  time "$@"
}

mkdir -p out assets
os=${target%/*}
arch=${target#*/}
dir="out/$os-$arch"
cli="envoy-infra-$os-$arch"
mkdir -p "$dir" "out/$cli"
build_env=(env CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" GOPACKAGESDRIVER=off)
time_phase "$target Go builds" "${build_env[@]}" go -C packages/envoy/infra build -trimpath \
  "${cli_flags[@]}" "-ldflags=./cmd/pulumi-resource-envoy-infra=${plugin_flags[-1]#-ldflags=}" \
  -o "$workspace/$dir/" ./cmd/pulumi-resource-envoy-infra ./cmd/envoy-infra
mv "$dir/envoy-infra" "out/$cli/envoy-infra"
(cd packages/envoy/infra && time_phase "$target plugin notices" "${build_env[@]}" \
  ../../../scripts/go-third-party-notices.sh "$workspace/$dir/THIRD_PARTY_NOTICES" \
  ./cmd/pulumi-resource-envoy-infra)
time_phase "$target plugin archive" tar czf \
  "assets/pulumi-resource-envoy-infra-v$version-$os-$arch.tar.gz" -C "$dir" \
  pulumi-resource-envoy-infra THIRD_PARTY_NOTICES
(cd packages/envoy/infra && time_phase "$target CLI notices" "${build_env[@]}" \
  ../../../scripts/go-third-party-notices.sh "$workspace/out/$cli/THIRD_PARTY_NOTICES" ./cmd/envoy-infra)
# Mise strips the CLI archive's top directory. Pulumi expects the plugin at its archive root.
time_phase "$target CLI archive" tar czf "assets/$cli.tar.gz" -C out \
  "$cli/envoy-infra" "$cli/THIRD_PARTY_NOTICES"

[ "$target" = linux/amd64 ] || exit 0
# Pulumi treats an unqualified path as a package name.
schema=$(pulumi package get-schema "$workspace/out/linux-amd64/pulumi-resource-envoy-infra")
jq '{name, version, pluginDownloadURL}' <<<"$schema"
# shellcheck disable=SC2016
jq -e --arg v "$version" --arg url "$plugin_url" \
  '.version == $v and .pluginDownloadURL == $url' <<<"$schema"
cli_version=$(out/envoy-infra-linux-amd64/envoy-infra --version)
echo "envoy-infra --version: $cli_version"
test "$cli_version" = "$version"
