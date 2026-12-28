#!/usr/bin/env bash
# Pre-build for release-pack-decision.sh: produce the same dist/ and legion/ that
# the release workflow's claude_envoy_build job creates via verify-build.sh.
#
# Usage (called by release-pack-decision.sh --pre-build):
#   release-pack-prebuild-claude.sh <package-dir> <staging-dir>
#
# Injects legion.daemonApiVersion into the manifest (matching
# release-claude-envoy-version.sh), builds bundles into <staging-dir>/build,
# then copies dist/ and legion/ into <package-dir> so bun pm pack includes them.
# release-pack-decision.sh restores the manifest and removes dist/ and legion/
# after packing.
set -euo pipefail

package_dir=${1:?package directory}
staging_dir=${2:?staging directory}

repo_root=$(cd "$package_dir/../.." && pwd -P)

# Inject daemonApiVersion into the manifest, matching the release workflow.
# release-claude-envoy-version.sh runs scripts/daemon-contract.sh; build.ts
# also injects it via pluginManifest() → daemonContract(), but the manifest
# on disk must carry it so the bundle plugin reads the same value.
contract=$(bash "$repo_root/scripts/daemon-contract.sh")
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract' \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"

# Build into the staging directory. build.ts --out produces dist/, legion/,
# skills/ and a package.json with the contract already inlined.
build_out="$staging_dir/build"
(cd "$package_dir" && bun scripts/build.ts --out "$build_out")

# Copy the built dist/ and legion/ into the package directory so bun pm pack
# picks them up via the files list.
rm -rf "$package_dir/dist" "$package_dir/legion"
cp -r "$build_out/dist" "$package_dir/dist"
cp -r "$build_out/legion" "$package_dir/legion"
