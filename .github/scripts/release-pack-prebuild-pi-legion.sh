#!/usr/bin/env bash
set -euo pipefail

isolated=${1:?isolated repo root}
package_dir=${2:?package directory}

contract=$(bash "$isolated/scripts/daemon-contract.sh")
manifest="$isolated/$package_dir/package.json"
jq --argjson contract "$contract" \
  '.legion.daemonApiVersion = $contract | .omp.extensions = ["dist/legion.js"]' \
  "$manifest" > "$manifest.tmp"
mv "$manifest.tmp" "$manifest"

(cd "$isolated/$package_dir" && bun run build)
