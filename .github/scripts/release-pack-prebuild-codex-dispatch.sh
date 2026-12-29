#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}
# staging_dir unused for dispatch
version=${3:-}
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)

if [ -n "$version" ]; then
  jq --arg v "$version" '.version = $v' "$package_dir/package.json" > "$package_dir/package.json.tmp" \
    && mv "$package_dir/package.json.tmp" "$package_dir/package.json"
fi

cd "$package_dir"
mkdir -p dist
bun build src/dispatch-server.ts --outfile dist/dispatch-server.js --target bun --format esm
bun build src/dispatch-hook.ts --outfile dist/dispatch-hook.js --target bun --format esm
"$root/packages/envoy-client/scripts/build-dispatch-cli.sh" dist
