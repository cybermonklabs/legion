#!/usr/bin/env bash
set -euo pipefail

package_dir=${1:?package directory}
staging_dir=${2:?staging directory}
version=${3:-}

repo_root=$(cd "$package_dir/../.." && pwd -P)

contract=$(bash "$repo_root/scripts/daemon-contract.sh")
filter='.legion.daemonApiVersion = $contract'
if [ -n "$version" ]; then
  filter="$filter | .version = \$v"
fi
jq --argjson contract "$contract" --arg v "${version:-0}" "$filter" \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"
if [ -n "$version" ]; then
  for m in "$package_dir"/.claude-plugin/plugin.json \
           "$package_dir"/.omp-plugin/plugin.json \
           "$package_dir"/codex/package.json \
           "$package_dir"/codex/.codex-plugin/plugin.json; do
    if [ -f "$m" ]; then
      jq --arg v "$version" '.version = $v' "$m" > "$m.tmp" && mv "$m.tmp" "$m"
    fi
  done
fi

build_out="$staging_dir/build"
(cd "$package_dir" && bun scripts/build.ts --out "$build_out")

rm -rf "$package_dir/dist" "$package_dir/legion"
cp -r "$build_out/dist" "$package_dir/dist"
cp -r "$build_out/legion" "$package_dir/legion"
