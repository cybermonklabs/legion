#!/usr/bin/env bash
# plugins/pi-dispatch/package.json rewritten for the tarball npm is handed, before the package is
# packed: its version set to the version this run releases, its omp.extensions pointed at the
# packed bundle, dist/extension.js, and its repository.url set to the repository this run publishes
# from. Nothing restores the manifest: this job's tree is discarded, and no job commits a version,
# so the committed manifest keeps whatever it last held.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-pi-dispatch-manifest.sh
#
# No arguments. It reads $VERSION, the version this run releases, which the step's `env:` carries
# from the version step, asks .github/scripts/repo-paths.sh for this repository's url, which that
# script derives from $GITHUB_REPOSITORY, and rewrites the manifest of the checkout in place. It
# names both by their paths from the repository root, so that is the working directory.
#
# Run from the repository root: VERSION=<version> .github/scripts/release-pi-dispatch-manifest.sh
# CI runs it in release.yaml's pi_dispatch_build job, at the step "Write the release into the
# manifest".
set -euo pipefail

# The committed manifest names the extension's source, src/extension.ts, so a checkout loads it
# without a build, and scripts/pi-plugin-prepack.sh refuses to pack any omp.extensions but the
# bundle. npm refuses a publish with provenance whose repository.url is not the publishing
# repository's, case for case, for the reason .github/scripts/release-pi-envoy-manifest-repository.sh
# gives, and the publish job packs nothing of its own.
url=$(.github/scripts/repo-paths.sh repository_url)
jq --arg v "${VERSION:?the version this run releases}" --arg u "$url" \
  '.version = $v | .omp.extensions = ["dist/extension.js"] | .repository.url = $u' \
  plugins/pi-dispatch/package.json > tmp.json
mv tmp.json plugins/pi-dispatch/package.json
