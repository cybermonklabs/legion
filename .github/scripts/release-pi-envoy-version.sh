#!/usr/bin/env bash
# packages/pi-envoy/package.json's version, set to the version this run releases before the package
# is packed, so the tarball npm is handed declares the version it is published at. Nothing restores
# the manifest: this job's tree is discarded, and no job commits a version, so the committed
# manifest keeps whatever it last held.
set -euo pipefail

jq --arg v "$VERSION" '.version = $v' \
  packages/pi-envoy/package.json > tmp.json \
  && mv tmp.json packages/pi-envoy/package.json
