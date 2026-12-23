#!/usr/bin/env bash
set -euo pipefail

contract=$(bash scripts/daemon-contract.sh)
jq --arg v "$VERSION" --argjson c "$contract" '.version = $v | .legion.daemonApiVersion = $c' \
  packages/pi-legion/package.json > tmp.json \
  && mv tmp.json packages/pi-legion/package.json
