#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}
staging_dir=${2:?staging directory}

claude_dir=$(cd "$package_dir/.." && pwd -P)

build_out="$staging_dir/claude-build"
(cd "$claude_dir" && bun scripts/build.ts --out "$build_out")

pack_from="$staging_dir/pack-from"
(cd "$claude_dir" && bun scripts/build.ts --codex-out "$pack_from" --dist "$build_out/dist")
