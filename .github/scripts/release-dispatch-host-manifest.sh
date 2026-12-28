#!/usr/bin/env bash


set -euo pipefail

pkg_dir="${PACKAGE:?set PACKAGE to the plugin directory}"
version="${VERSION:?set VERSION to the release version}"
manifest="$pkg_dir/package.json"
[ -f "$manifest" ] || { echo "no $manifest" >&2; exit 1; }

url=$(.github/scripts/repo-paths.sh repository_url)
jq --arg v "$version" --arg u "$url" \
  '.version = $v | .repository.url = $u' \
  "$manifest" > tmp.json
mv tmp.json "$manifest"
