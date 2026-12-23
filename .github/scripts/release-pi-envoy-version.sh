#!/usr/bin/env bash
set -euo pipefail

jq --arg v "$VERSION" '.version = $v' \
  packages/pi-envoy/package.json > tmp.json \
  && mv tmp.json packages/pi-envoy/package.json
