#!/usr/bin/env bash
# The package's copy of every mirrored row, read before the fault: each row's blob is asked for
# with no credential at all, at the address .github/scripts/ci-tools.sh builds, and a row the
# registry answers anything but 200 for fails the job, because a pass recorded for a second source
# that is not there is a pass for nothing.
#
# Who runs it: the x86_64 tool fallback proof, .github/ci/jobs/tool-fallback.test.sh, first of its
# steps;
# .github/ci-notes/ci-job-tool-fallback.md#why-the-packages-blob-is-read-for-every-mirrored-row says
# why a cold row is a refusal here where the filler leaves one green. It takes no argument, and
# runs from the root of the copy of that target's files, which holds it.
#
# Run from the repository root: .github/scripts/tool-fallback-package-blobs.sh
# CI runs it in //.github/ci/jobs:tool_fallback_test.
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
registry=$(ci_tools_registry)
token=$(ci_tools_ghcr_token)
rows=$(ci_tools_rows ghcr-mirror)
cold=""
for row in $rows; do
  url=$(ci_tools_blob_url "$row")
  # The HEAD every reader of the package makes (ci_tools_registry_head): the bearer on
  # standard input, in no process's command line, and with the first request alone, so
  # a redirect to the store that holds the blob is followed with no token.
  status=$(ci_tools_registry_head "$token" /dev/null "$url")
  echo "$row: $registry answers $status for $url"
  [ "$status" = 200 ] || cold="$cold $row"
done
if [ -n "$cold" ]; then
  echo "::error::the package answered no 200 for the blob of$cold (each answer is above), so this job would record a pass for a second source that is not there; ci.yaml's changes job, which every shard needs, fills it with .github/scripts/mirror-ci-tools.sh, where a cold row stays green on purpose" >&2
  exit 1
fi
