#!/usr/bin/env bash
# packages/pi-legion/package.json's repository.url, rewritten to the repository this run
# publishes from, before the package is packed. npm verifies a provenance publish against that
# field, so the tarball has to carry the right one.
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
