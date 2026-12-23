#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
registry=$(ci_tools_registry)
token=$(ci_tools_ghcr_token)
rows=$(ci_tools_rows ghcr-mirror)
cold=""
for row in $rows; do
  url=$(ci_tools_blob_url "$row")
  status=$(ci_tools_registry_head "$token" /dev/null "$url")
  echo "$row: $registry answers $status for $url"
  [ "$status" = 200 ] || cold="$cold $row"
done
if [ -n "$cold" ]; then
  echo "::error::the package answered no 200 for the blob of$cold (each answer is above), so this job would record a pass for a second source that is not there; the ci-images job of .github/workflows/image-publish.yaml fills it with .github/scripts/mirror-ci-tools.sh on each push to main, where a cold row stays green on purpose" >&2
  exit 1
fi
