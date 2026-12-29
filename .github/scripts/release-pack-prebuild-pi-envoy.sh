#!/usr/bin/env bash
# Pre-build for the pi-envoy content comparison. Replicates the publisher's
# release-pi-envoy-version.sh, release-pi-envoy-extensions.sh and the package's
# bun build, so the packed tarball matches what the build job produces at the
# same version. release-pack-decision.sh saves and restores package.json.
set -euo pipefail

package_dir=${1:?package directory}
# staging_dir unused
version=${3:-}

repo_root=$(cd "$package_dir/../.." && pwd -P)

# Stamp the daemon contract, as release-pi-legion-version.sh does for pi-legion
# and release-pack-prebuild-claude.sh does for claude-envoy. pi-envoy does not
# embed the contract in its manifest today, so this is a no-op filter kept for
# parity; it will start mattering if the publisher adds it.
filter=''
if [ -n "$version" ]; then
  filter='.version = $v'
fi

# Point extensions at the packed bundle, as release-pi-envoy-extensions.sh does.
ext_filter='.omp.extensions = ["dist/envoy.js"]'
if [ -n "$filter" ]; then
  filter="$filter | $ext_filter"
else
  filter="$ext_filter"
fi

jq --arg v "${version:-0}" "$filter" \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"

# Build the bundle, as the package's "build" script does.
(cd "$package_dir" && bun build extensions/envoy.ts --outdir dist --target bun --format esm --minify-whitespace \
  --external @oh-my-pi/pi-ai --external @oh-my-pi/pi-coding-agent --external @oh-my-pi/pi-tui --external @oh-my-pi/pi-utils)
# Build the dispatch CLI shim, as the second half of the package's "build" script does.
"$repo_root/packages/envoy-client/scripts/build-dispatch-cli.sh" "$package_dir/dist"
