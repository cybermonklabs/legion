#!/usr/bin/env bash
# packages/pi-envoy/package.json's version, set to the version this run releases before the package
# is packed, so the tarball npm is handed declares the version it is published at. Nothing restores
# the manifest: this job's tree is discarded, and no job commits a version, so the committed
# manifest keeps whatever it last held.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-pi-envoy-version.sh
#
# No arguments. It reads $VERSION, the version this run releases, which the step's `env:` carries
# from the version step, and rewrites the manifest of the checkout in place, named by its path from
# the repository root, so that is the working directory.
#
# Run from the repository root: VERSION=<version> .github/scripts/release-pi-envoy-version.sh
# CI runs it in release.yaml's pi_envoy_build job, at the step "Set release version".
set -euo pipefail

jq --arg v "$VERSION" '.version = $v' \
  packages/pi-envoy/package.json > tmp.json \
  && mv tmp.json packages/pi-envoy/package.json
