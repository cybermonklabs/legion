#!/usr/bin/env bash
set -euo pipefail

version=${VERSION:?release version}
workspace=${GITHUB_WORKSPACE:?checkout path}
plugin_url=$(.github/scripts/repo-paths.sh plugin_download_url)
# Pulumi treats an unqualified path as a package name.
schema=$(pulumi package get-schema "$workspace/out/linux-amd64/pulumi-resource-envoy-infra")
jq '{name, version, pluginDownloadURL}' <<<"$schema"
# shellcheck disable=SC2016
jq -e --arg v "$version" --arg url "$plugin_url" \
  '.version == $v and .pluginDownloadURL == $url' <<<"$schema"
cli_version=$(out/envoy-infra-linux-amd64/envoy-infra --version)
echo "envoy-infra --version: $cli_version"
test "$cli_version" = "$version"
