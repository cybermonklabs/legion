#!/usr/bin/env bash
# packages/pi-envoy/package.json's omp.extensions, pointed at the packed bundle, dist/envoy.js,
# before the package is packed.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-pi-envoy-extensions.sh
#
# No arguments and no variables: it rewrites the manifest of the checkout in place, named by its
# path from the repository root, so that is the working directory.
#
# Run from the repository root: .github/scripts/release-pi-envoy-extensions.sh
# CI runs it in release.yaml's pi_envoy_build job, at the step "Point extensions at the packed
# bundle".
set -euo pipefail

# The committed manifest keeps the source path (extensions/envoy.ts) so repo checkouts
# (dev sessions) load the source without a build. The published tarball ships only the
# self-contained dist bundle, and scripts/pi-plugin-prepack.sh refuses to pack any other
# omp.extensions. Nothing restores the manifest: this job's tree is discarded, and no job
# commits a version, so the committed manifest keeps whatever it last held.
jq '.omp.extensions = ["dist/envoy.js"]' \
  packages/pi-envoy/package.json > tmp.json \
  && mv tmp.json packages/pi-envoy/package.json
