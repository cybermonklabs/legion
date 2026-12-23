#!/usr/bin/env bash
set -euo pipefail

jq '.omp.extensions = ["dist/envoy.js"]' \
  packages/pi-envoy/package.json > tmp.json \
  && mv tmp.json packages/pi-envoy/package.json
