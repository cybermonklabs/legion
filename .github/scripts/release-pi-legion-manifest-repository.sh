#!/usr/bin/env bash
# packages/pi-legion/package.json's repository.url, rewritten to the repository this run
# publishes from, before the package is packed. npm verifies a provenance publish against that
# field, so the tarball has to carry the right one.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-pi-legion-manifest-repository.sh
#
# No arguments and no variables of its own: it asks .github/scripts/repo-paths.sh for this
# repository's url, which that script derives from $GITHUB_REPOSITORY, and rewrites the manifest of
# the checkout in place. It names both by their paths from the repository root, so that is the
# working directory.
#
# Run from the repository root: .github/scripts/release-pi-legion-manifest-repository.sh
# CI runs it in release.yaml's pi_legion_build job, at the step "Point the manifest at the
# publishing repository".
set -euo pipefail

# As in pi_envoy_build, and for the reason .github/scripts/release-pi-envoy-manifest-repository.sh
# gives: npm refuses a publish with
# provenance whose repository.url is not the publishing repository's, case for case, and
# the publish job packs nothing of its own. The committed manifest keeps today's
# repository; this writes whichever one the job runs in, and this job's tree is
# discarded.
url=$(.github/scripts/repo-paths.sh repository_url)
jq --arg u "$url" '.repository.url = $u' \
  packages/pi-legion/package.json > tmp.json \
  && mv tmp.json packages/pi-legion/package.json
