#!/usr/bin/env bash
# Pre-build for the pi-legion content comparison. Replicates the publisher's
# release-pi-legion-version.sh, release-pi-legion-extensions.sh and the
# package's bun build, so the packed tarball matches what the build job
# produces at the same version. release-pack-decision.sh saves and restores
# package.json.
set -euo pipefail

package_dir=${1:?package directory}
# staging_dir unused
version=${3:-}

repo_root=$(cd "$package_dir/../.." && pwd -P)

# Stamp the daemon contract and version, as release-pi-legion-version.sh does.
contract=$(bash "$repo_root/scripts/daemon-contract.sh")
filter='.legion.daemonApiVersion = $contract'
if [ -n "$version" ]; then
  filter="$filter | .version = \$v"
fi

# Point extensions at the packed bundle, as release-pi-legion-extensions.sh does.
filter="$filter | .omp.extensions = [\"dist/legion.js\"]"

jq --argjson contract "$contract" --arg v "${version:-0}" "$filter" \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"

# Build the bundle, as the package's "build" script does.
(cd "$package_dir" && bun build extensions/legion.ts --outdir dist --target bun --format esm --minify-whitespace \
  --external @oh-my-pi/pi-ai --external @oh-my-pi/pi-coding-agent --external @oh-my-pi/pi-tui --external @oh-my-pi/pi-utils)
