#!/usr/bin/env bash
set -euo pipefail

url=$(.github/scripts/repo-paths.sh repository_url)
manifest="${PACKAGE:?the plugin directory}/package.json"
jq --arg v "${VERSION:?the version this run releases}" --arg u "$url" \
  '.version = $v | .repository.url = $u' \
  "$manifest" > tmp.json
mv tmp.json "$manifest"
