#!/usr/bin/env bash
# Reference prebuild for the identity test baseline.
# This is a frozen copy of release-pack-prebuild-codex.sh.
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

# package_dir is the codex subdirectory (e.g. packages/claude-envoy/codex).
# The build scripts and host manifests live in the claude-envoy parent.
claude_dir="$isolated/$(dirname "$package_dir")"
codex_dir="$isolated/$package_dir"

# The pack-decision stamps version and repository.url in the codex
# package.json (the pack root).  Stamp the remaining manifests the
# publisher touches, mirroring release-claude-envoy-version.sh and
# release-claude-envoy-manifest-repository.sh.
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
