#!/usr/bin/env bash
# Reference prebuild for the identity test baseline.
# This is a frozen copy of release-pack-prebuild-pi-dispatch.sh.
# The identity test packs the baseline with this script and the
# candidate with the production script.  A production change that
# adds a packaged file makes the comparison return "changed."
# Update this file only after reviewing the production change.
set -euo pipefail

isolated=${1:?isolated repo root}
package_dir=${2:?package directory}

manifest="$isolated/$package_dir/package.json"
jq '.omp.extensions = ["dist/extension.js"]' \
  "$manifest" > "$manifest.tmp"
mv "$manifest.tmp" "$manifest"

(cd "$isolated/$package_dir" && bun run build)
