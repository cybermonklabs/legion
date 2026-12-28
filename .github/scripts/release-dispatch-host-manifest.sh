#!/usr/bin/env bash
# Set the version and repository URL in the manifest of a dispatch host plugin.
# Used by the claude_code_dispatch_build and codex_dispatch_build release jobs.
#
# Environment:
#   PACKAGE  — the plugin directory relative to the repository root
#              (packages/claude-code-dispatch or plugins/codex-dispatch)
#   VERSION  — the version this release publishes
#
# Run from the repository root:
#   PACKAGE=packages/claude-code-dispatch VERSION=1.2.3 \
#     .github/scripts/release-dispatch-host-manifest.sh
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
