#!/usr/bin/env bash
set -euo pipefail

isolated=${1:?isolated repo root}
package_dir=${2:?package directory}

manifest="$isolated/$package_dir/package.json"
jq '.omp.extensions = ["dist/extension.js"]' \
  "$manifest" > "$manifest.tmp"
mv "$manifest.tmp" "$manifest"

(cd "$isolated/$package_dir" && bun run build)
