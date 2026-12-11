#!/usr/bin/env bash
# packages/pi-legion/package.json's version, set to the version this run releases, and its
# legion.daemonApiVersion, set to the daemon API contract of this tree (scripts/daemon-contract.sh),
# before the package is packed, so the tarball npm is handed declares both. Nothing restores the
# manifest: this job's tree is discarded, and no job commits a version, so the committed manifest
# keeps whatever it last held.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-pi-legion-version.sh
#
# No arguments. It reads $VERSION, the version this run releases, which the step's `env:` carries
# from the version step, runs scripts/daemon-contract.sh and rewrites the manifest of the checkout
# in place, each named by its path from the repository root, so that is the working directory.
#
# Run from the repository root: VERSION=<version> .github/scripts/release-pi-legion-version.sh
# CI runs it in release.yaml's pi_legion_build job, at the step "Set release version".
set -euo pipefail

contract=$(bash scripts/daemon-contract.sh)
jq --arg v "$VERSION" --argjson c "$contract" '.version = $v | .legion.daemonApiVersion = $c' \
  packages/pi-legion/package.json > tmp.json \
  && mv tmp.json packages/pi-legion/package.json
