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

url=$("$isolated/.github/scripts/repo-paths.sh" repository_url)
for host in "$isolated/$package_dir/.claude-plugin/plugin.json" \
            "$isolated/$package_dir/.omp-plugin/plugin.json" \
            "$isolated/$package_dir/codex/.codex-plugin/plugin.json"; do
  [ -f "$host" ] || continue
  stamp "$host" --arg v "$previous" '.version = $v'
done
codex_manifest="$isolated/$package_dir/codex/package.json"
if [ -f "$codex_manifest" ]; then
  stamp "$codex_manifest" --arg v "$previous" --arg u "$url" \
    '.version = $v | .repository.url = $u'
fi

contract=$(bash "$isolated/scripts/daemon-contract.sh")
manifest="$isolated/$package_dir/package.json"
stamp "$manifest" --argjson contract "$contract" \
  '.legion.daemonApiVersion = $contract'

build_out="$staging/build"
(cd "$isolated/$package_dir" && bun scripts/build.ts --out "$build_out")

rm -rf "$isolated/$package_dir/dist" "$isolated/$package_dir/legion"
cp -r "$build_out/dist" "$isolated/$package_dir/dist"
cp -r "$build_out/legion" "$isolated/$package_dir/legion"

if [ -n "${LEGION_CLI_CARRY_VERSION:-}" ]; then
  legion-cli-release --repo "$isolated" carry claude-envoy "$isolated/$package_dir" \
    --version "$LEGION_CLI_CARRY_VERSION" --sums "${LEGION_CLI_CARRY_SUMS:?}"
fi
