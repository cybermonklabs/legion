#!/usr/bin/env bash
# Check the stamped provider schema that release-envoy-infra.yaml's smoke test reads through Pulumi.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")"
url=$(GITHUB_REPOSITORY=cybermonklabs/legion ../../../.github/scripts/repo-paths.sh plugin_download_url)
go build -ldflags "-X main.version=1.2.3 -X 'github.com/sjawhar/envoy/infra/provider.downloadURL=$url'" \
  -o "$TEST_TMPDIR/pr" ./cmd/pulumi-resource-envoy-infra
# shellcheck disable=SC2016 # Pulumi's placeholder, not a shell expansion.
pulumi package get-schema "$TEST_TMPDIR/pr" | jq -e '.version == "1.2.3" and .pluginDownloadURL == "https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}"'
