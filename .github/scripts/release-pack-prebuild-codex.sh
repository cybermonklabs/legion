#!/usr/bin/env bash
set -euo pipefail

isolated=${1:?isolated repo root}
package_dir=${2:?package directory}
staging=${3:?staging directory}
previous=${4:?previous version}

# The pack-decision stamps version and repository.url in the main
# package.json (claude-envoy's).  Stamp the remaining manifests the
# publisher touches, mirroring release-claude-envoy-version.sh and
# release-claude-envoy-manifest-repository.sh.
url=$("$isolated/.github/scripts/repo-paths.sh" repository_url)
claude_dir="$isolated/$package_dir"
for host in "$claude_dir/.claude-plugin/plugin.json" \
            "$claude_dir/.omp-plugin/plugin.json" \
            "$claude_dir/codex/.codex-plugin/plugin.json"; do
  [ -f "$host" ] || continue
  jq --arg v "$previous" '.version = $v' "$host" > "$host.tmp"
  mv "$host.tmp" "$host"
done
codex_manifest="$claude_dir/codex/package.json"
if [ -f "$codex_manifest" ]; then
  jq --arg v "$previous" --arg u "$url" '.version = $v | .repository.url = $u' \
    "$codex_manifest" > "$codex_manifest.tmp"
  mv "$codex_manifest.tmp" "$codex_manifest"
fi

contract=$(bash "$isolated/scripts/daemon-contract.sh")
manifest="$claude_dir/package.json"
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract' \
  "$manifest" > "$manifest.tmp"
mv "$manifest.tmp" "$manifest"

build_out="$staging/claude-build"
(cd "$claude_dir" && bun scripts/build.ts --out "$build_out")

rm -rf "$claude_dir/dist" "$claude_dir/legion"
cp -r "$build_out/dist" "$claude_dir/dist"
cp -r "$build_out/legion" "$claude_dir/legion"

pack_from="$staging/pack-from"
(cd "$claude_dir" && bun scripts/build.ts --codex-out "$pack_from" --dist dist)
