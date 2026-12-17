#!/usr/bin/env bash
# The repository.url of packages/claude-envoy/package.json and of its Codex package's
# packages/claude-envoy/codex/package.json, rewritten to the repository this run publishes from,
# before the packages are packed. npm verifies a provenance publish against that field, so each
# tarball has to carry the right one.
set -euo pipefail

# As in pi_envoy_build, and for the reason .github/scripts/release-pi-envoy-manifest-repository.sh
# gives: npm refuses a publish with
# provenance whose repository.url is not the publishing repository's, case for case, and
# the publish job packs nothing of its own. The committed manifest keeps today's
# repository; this writes whichever one the job runs in, and this job's tree is
# discarded.
url=$(.github/scripts/repo-paths.sh repository_url)
for manifest in packages/claude-envoy/package.json packages/claude-envoy/codex/package.json; do
  # Two commands, not one `&&` list: `set -e` ignores the failure of any command of such a list
  # but the last, so a manifest jq cannot parse would leave the step green and that manifest
  # unwritten (packages/claude-envoy/tests/release-manifest-repository.test.ts).
  jq --arg u "$url" '.repository.url = $u' "$manifest" > tmp.json
  mv tmp.json "$manifest"
done
