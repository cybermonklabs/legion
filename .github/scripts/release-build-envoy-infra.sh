#!/usr/bin/env bash
set -euo pipefail

version=${VERSION:?release version}
workspace=${GITHUB_WORKSPACE:?checkout path}
# Pulumi fills in the literal ${VERSION} in this URL when it downloads the plugin.
plugin_url=$(.github/scripts/repo-paths.sh plugin_download_url)
stamp=packages/envoy/scripts/nats-server-stamp.sh
version_flags="-X main.version=$version"
mapfile -t cli_flags < <("$stamp" "$version_flags")
mapfile -t plugin_flags < <("$stamp" "$version_flags -X 'github.com/sjawhar/envoy/infra/provider.downloadURL=$plugin_url'")
declare -A checked_cli_notices=()

time_phase() {
  local phase=$1
  shift
  local TIMEFORMAT="$phase: elapsed=%R s user=%U s system=%S s"
  time "$@"
}

mkdir -p out assets
for target in $(jq -r '.["envoy-infra"][]' .github/envoy-infra-targets.json); do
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

  cli_deps=$(time_phase "$target CLI dependency list" "${build_env[@]}" go -C packages/envoy/infra list -deps \
    -json=ImportPath,Name,Dir,Goroot,Module ./cmd/envoy-infra |
    jq -csS '
      [.[] | select(.Goroot != true)] | sort_by(.ImportPath)
      | if length == 0 then error("envoy-infra package list is empty") else . end
    ' | sha256sum)
  cli_deps=${cli_deps%% *}
  notices="$workspace/out/$cli/THIRD_PARTY_NOTICES"
  cached_notices=${checked_cli_notices[$cli_deps]:-}
  if [[ -n "$cached_notices" ]]; then
    cp "$cached_notices" "$notices"
    printf 'Reused checked CLI notices for %s\n' "$target"
  else
    (cd packages/envoy/infra && time_phase "$target CLI notices" "${build_env[@]}" \
      ../../../scripts/go-third-party-notices.sh "$notices" ./cmd/envoy-infra)
    checked_cli_notices[$cli_deps]=$notices
  fi
  # Mise strips the CLI archive's top directory. Pulumi expects the plugin at its archive root.
  time_phase "$target CLI archive" tar czf "assets/$cli.tar.gz" -C out \
    "$cli/envoy-infra" "$cli/THIRD_PARTY_NOTICES"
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
