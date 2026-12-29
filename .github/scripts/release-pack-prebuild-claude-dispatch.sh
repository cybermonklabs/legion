#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}
# staging_dir unused for dispatch
version=${3:-}

if [ -n "$version" ]; then
  jq --arg v "$version" '.version = $v' "$package_dir/package.json" > "$package_dir/package.json.tmp" \
    && mv "$package_dir/package.json.tmp" "$package_dir/package.json"
fi

(cd "$package_dir" && bun scripts/build.ts)
