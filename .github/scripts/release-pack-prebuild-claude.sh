#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}
staging_dir=${2:?staging directory}

repo_root=$(cd "$package_dir/../.." && pwd -P)

contract=$(bash "$repo_root/scripts/daemon-contract.sh")
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract' \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"

build_out="$staging_dir/build"
(cd "$package_dir" && bun scripts/build.ts --out "$build_out")

rm -rf "$package_dir/dist" "$package_dir/legion"
cp -r "$build_out/dist" "$package_dir/dist"
cp -r "$build_out/legion" "$package_dir/legion"
