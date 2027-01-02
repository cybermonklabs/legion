#!/usr/bin/env bash
set -euo pipefail

isolated=${1:?isolated repo root}
package_dir=${2:?package directory}
staging=${3:?staging directory}
previous=${4:?previous version}

stamp() {
  local target=$1; shift
  (
    tmp=$(mktemp "${target}.XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    jq "$@" "$target" > "$tmp"
    chmod --reference="$target" "$tmp"
    mv "$tmp" "$target"
  )
}

claude_dir="$isolated/$(dirname "$package_dir")"
codex_dir="$isolated/$package_dir"

url=$("$isolated/.github/scripts/repo-paths.sh" repository_url)
for host in "$claude_dir/.claude-plugin/plugin.json" \
            "$claude_dir/.omp-plugin/plugin.json" \
            "$codex_dir/.codex-plugin/plugin.json"; do
  [ -f "$host" ] || continue
  stamp "$host" --arg v "$previous" '.version = $v'
done
claude_manifest="$claude_dir/package.json"
if [ -f "$claude_manifest" ]; then
  stamp "$claude_manifest" --arg v "$previous" --arg u "$url" \
    '.version = $v | .repository.url = $u'
fi

contract=$(bash "$isolated/scripts/daemon-contract.sh")
stamp "$claude_manifest" --argjson contract "$contract" \
  '.legion.daemonApiVersion = $contract'

build_out="$staging/claude-build"
(cd "$claude_dir" && bun scripts/build.ts --out "$build_out")

rm -rf "$claude_dir/dist" "$claude_dir/legion"
cp -r "$build_out/dist" "$claude_dir/dist"
cp -r "$build_out/legion" "$claude_dir/legion"

pack_from="$staging/pack-from"
(cd "$claude_dir" && bun scripts/build.ts --codex-out "$pack_from" --dist dist)

if [ -n "${LEGION_CLI_CARRY_VERSION:-}" ]; then
  legion-cli-release --repo "$isolated" carry codex-envoy "$pack_from" \
    --version "$LEGION_CLI_CARRY_VERSION" --sums "${LEGION_CLI_CARRY_SUMS:?}"
fi
