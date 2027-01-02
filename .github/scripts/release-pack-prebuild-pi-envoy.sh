#!/usr/bin/env bash
set -euo pipefail

isolated=${1:?isolated repo root}
package_dir=${2:?package directory}

manifest="$isolated/$package_dir/package.json"
jq '.omp.extensions = ["dist/envoy.js"]' \
  "$manifest" > "$manifest.tmp"
mv "$manifest.tmp" "$manifest"

(cd "$isolated/$package_dir" && bun run build)

if [ -n "${LEGION_CLI_CARRY_VERSION:-}" ]; then
  legion-cli-release --repo "$isolated" carry pi-envoy "$isolated/$package_dir" \
    --version "$LEGION_CLI_CARRY_VERSION" --sums "${LEGION_CLI_CARRY_SUMS:?}"
fi
