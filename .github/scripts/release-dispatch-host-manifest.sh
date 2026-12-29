#!/usr/bin/env bash


set -euo pipefail

pkg_dir="${PACKAGE:?set PACKAGE to the plugin directory}"
version="${VERSION:?set VERSION to the release version}"
manifest="$pkg_dir/package.json"
[ -f "$manifest" ] || { echo "no $manifest" >&2; exit 1; }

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

url=$(.github/scripts/repo-paths.sh repository_url)
stamp "$manifest" --arg v "$version" --arg u "$url" \
  '.version = $v | .repository.url = $u'

for host in "$pkg_dir/.codex-plugin/plugin.json" \
            "$pkg_dir/.claude-plugin/plugin.json" \
            "$pkg_dir/.omp-plugin/plugin.json"; do
  [ -f "$host" ] || continue
  stamp "$host" --arg v "$version" '.version = $v'
done
