#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}

jq '.omp.extensions = ["dist/extension.js"]' \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"

(cd "$package_dir" && bun run build)
