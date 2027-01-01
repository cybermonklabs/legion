#!/usr/bin/env bash
set -euo pipefail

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
manifest="${PACKAGE:?the plugin directory}/package.json"
stamp "$manifest" --arg v "${VERSION:?the version this run releases}" --arg u "$url" \
  '.version = $v | .repository.url = $u'

for host in "$PACKAGE/.codex-plugin/plugin.json" "$PACKAGE/.claude-plugin/plugin.json"; do
  [ -f "$host" ] || continue
  stamp "$host" --arg v "$VERSION" '.version = $v'
done
