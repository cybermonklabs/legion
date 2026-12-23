#!/usr/bin/env bash
set -euo pipefail

jq '.omp.extensions = ["dist/legion.js"]' \
  packages/pi-legion/package.json > tmp.json \
  && mv tmp.json packages/pi-legion/package.json
