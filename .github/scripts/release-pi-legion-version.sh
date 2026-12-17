#!/usr/bin/env bash
# packages/pi-legion/package.json's version, set to the version this run releases, and its
# legion.daemonApiVersion, set to the daemon API contract of this tree (scripts/daemon-contract.sh),
# before the package is packed, so the tarball npm is handed declares both. Nothing restores the
# manifest: this job's tree is discarded, and no job commits a version, so the committed manifest
# keeps whatever it last held.
set -euo pipefail

contract=$(bash scripts/daemon-contract.sh)
jq --arg v "$VERSION" --argjson c "$contract" '.version = $v | .legion.daemonApiVersion = $c' \
  packages/pi-legion/package.json > tmp.json \
  && mv tmp.json packages/pi-legion/package.json
