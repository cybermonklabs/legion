#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}

repo_root=$(cd "$package_dir/../.." && pwd -P)

contract=$(bash "$repo_root/scripts/daemon-contract.sh")
jq --argjson contract "$contract" \
  '.legion.daemonApiVersion = $contract | .omp.extensions = ["dist/legion.js"]' \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"

(cd "$package_dir" && bun run build)
