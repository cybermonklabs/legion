#!/usr/bin/env bash
# Pre-build for release-pack-decision.sh: produce the same codex package that
# the release workflow's codex_envoy_build job creates via build.ts --codex-out.
#
# Usage (called by release-pack-decision.sh --pre-build):
#   release-pack-prebuild-codex.sh <package-dir> <staging-dir>
#
# <package-dir> is packages/claude-envoy/codex; the Claude Envoy root is its
# parent.  The script builds Claude Envoy's dist/ first (matching the production
# workflow, which builds claude before codex), then runs build.ts --codex-out to
# assemble the full codex package at <staging-dir>/pack-from/.  The pack-decision
# script packs from that directory instead of from <package-dir>.
set -euo pipefail

package_dir=${1:?package directory}
staging_dir=${2:?staging directory}

# The Claude Envoy root is the parent of the codex/ directory.
claude_dir=$(cd "$package_dir/.." && pwd -P)
repo_root=$(cd "$claude_dir/../.." && pwd -P)

# Save the Claude manifest; the pack-decision script saves only the codex
# manifest (package_dir/package.json), not the Claude one we modify here.
saved_claude="$staging_dir/claude-package.json.saved"
cp "$claude_dir/package.json" "$saved_claude"
restore_claude() { mv "$saved_claude" "$claude_dir/package.json"; }
trap restore_claude EXIT

# Inject daemonApiVersion into the Claude manifest, matching production.
# The build reads this manifest and inlines it into the bundle.
contract=$(bash "$repo_root/scripts/daemon-contract.sh")
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract' \
  "$claude_dir/package.json" > "$claude_dir/package.json.tmp"
mv "$claude_dir/package.json.tmp" "$claude_dir/package.json"

# Build Claude Envoy's dist/.  The codex build uses --dist to copy from it,
# matching the production workflow where codex_envoy_build first runs
# verify-build.sh then passes --dist dist.
build_out="$staging_dir/claude-build"
(cd "$claude_dir" && bun scripts/build.ts --out "$build_out")

# Build the Codex package at pack-from/, using the Claude-built dist/.
# This matches: bun scripts/build.ts --codex-out "$RUNNER_TEMP/codex-envoy" --dist dist
pack_from="$staging_dir/pack-from"
(cd "$claude_dir" && bun scripts/build.ts --codex-out "$pack_from" --dist "$build_out/dist")
