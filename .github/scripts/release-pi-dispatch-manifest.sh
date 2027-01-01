#!/usr/bin/env bash
set -euo pipefail

url=$(.github/scripts/repo-paths.sh repository_url)
jq --arg v "${VERSION:?the version this run releases}" --arg u "$url" \
  '.version = $v | .omp.extensions = ["dist/extension.js"] | .repository.url = $u' \
  plugins/pi-dispatch/package.json > tmp.json
mv tmp.json plugins/pi-dispatch/package.json
