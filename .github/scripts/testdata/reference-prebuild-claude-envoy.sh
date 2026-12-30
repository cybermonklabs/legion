#!/usr/bin/env bash
# Reference prebuild for the identity test baseline.
# This is a frozen copy of release-pack-prebuild-claude.sh.
# The identity test packs the baseline with this script and the
# candidate with the production script.  A production change that
# adds a packaged file makes the comparison return "changed."
# Update this file only after reviewing the production change.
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

# The pack-decision stamps version and repository.url in the main
# package.json.  Stamp the remaining manifests the publisher touches.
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
