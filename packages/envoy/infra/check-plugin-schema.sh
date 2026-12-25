#!/usr/bin/env bash
set -euo pipefail

runfiles=${TEST_SRCDIR:?check-plugin-schema.sh runs under bazel test, which sets TEST_SRCDIR}
# shellcheck disable=SC2016 # Pulumi's placeholder, not a shell expansion.
want='https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}'
url=$(GITHUB_REPOSITORY=cybermonklabs/legion "$runfiles/_main/.github/scripts/repo-paths.sh" plugin_download_url)
if [ "$url" != "$want" ]; then
  echo "check-plugin-schema.sh: repo-paths.sh plugin_download_url is $url, want $want" >&2
  exit 1
fi

export PULUMI_HOME="$TEST_TMPDIR/pulumi-home" PULUMI_SKIP_UPDATE_CHECK=true
provider="$runfiles/${ENVOY_INFRA_PROVIDER:?the runfile of the provider, which plugin_schema sets}"
pulumi package get-schema "$provider" |
  jq -e --arg url "${ENVOY_INFRA_STAMPED_URL:?the stamped URL, which plugin_schema sets}" \
    '.version == "1.2.3" and .pluginDownloadURL == $url'
