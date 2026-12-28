#!/usr/bin/env bash
# Pre-build for release-pack-decision.sh: build dist/ for the
# claude-code-dispatch plugin.
#
# Usage (called by release-pack-decision.sh --pre-build):
#   release-pack-prebuild-claude-dispatch.sh <package-dir> <staging-dir>
#
# Runs the plugin's build.ts to produce dist/. The plugin's prepack
# script (dispatch-pack-skills.sh) stages skills during bun pm pack;
# this script handles only the TypeScript build that prepack does not.
# release-pack-decision.sh restores the manifest and removes dist/
# after packing.
set -euo pipefail

package_dir=${1:?package directory}
# staging_dir unused; build output goes into the package tree

# Build dist/ (bundles dispatch-server, session-hook, session-title-hook,
# dispatch from envoy-client)
(cd "$package_dir" && bun scripts/build.ts)
