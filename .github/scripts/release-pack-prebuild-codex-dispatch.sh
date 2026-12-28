#!/usr/bin/env bash
# Pre-build for release-pack-decision.sh: build dist/ for the
# codex-dispatch plugin.
#
# Usage (called by release-pack-decision.sh --pre-build):
#   release-pack-prebuild-codex-dispatch.sh <package-dir> <staging-dir>
#
# Runs the same bun build commands the plugin's package.json build
# script uses to produce dist/dispatch-server.js and dist/dispatch-hook.js.
# release-pack-decision.sh restores the manifest and removes dist/
# after packing.
set -euo pipefail

package_dir=${1:?package directory}
# staging_dir unused; build output goes into the package tree

cd "$package_dir"
mkdir -p dist
bun build src/dispatch-server.ts --outfile dist/dispatch-server.js --target bun --format esm
bun build src/dispatch-hook.ts --outfile dist/dispatch-hook.js --target bun --format esm
