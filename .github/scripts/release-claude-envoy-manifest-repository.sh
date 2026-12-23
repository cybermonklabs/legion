#!/usr/bin/env bash
set -euo pipefail

url=$(.github/scripts/repo-paths.sh repository_url)
for manifest in packages/claude-envoy/package.json packages/claude-envoy/codex/package.json; do
  jq --arg u "$url" '.repository.url = $u' "$manifest" > tmp.json
  mv tmp.json "$manifest"
done
