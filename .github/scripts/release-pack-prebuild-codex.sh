#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}
staging_dir=${2:?staging directory}

claude_dir=$(cd "$package_dir/.." && pwd -P)
repo_root=$(cd "$claude_dir/../.." && pwd -P)

saved_claude="$staging_dir/claude-package.json.saved"
cp "$claude_dir/package.json" "$saved_claude"
restore_claude() { mv "$saved_claude" "$claude_dir/package.json"; }
trap restore_claude EXIT

contract=$(bash "$repo_root/scripts/daemon-contract.sh")
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract' \
  "$claude_dir/package.json" > "$claude_dir/package.json.tmp"
mv "$claude_dir/package.json.tmp" "$claude_dir/package.json"

build_out="$staging_dir/claude-build"
(cd "$claude_dir" && bun scripts/build.ts --out "$build_out")

pack_from="$staging_dir/pack-from"
(cd "$claude_dir" && bun scripts/build.ts --codex-out "$pack_from" --dist "$build_out/dist")
