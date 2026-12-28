#!/usr/bin/env bash
# Set the version and publishing repository in a cipher plugin's manifest.
#
# Usage:
#   PACKAGE=plugins/<name> VERSION=<version> .github/scripts/release-cipher-manifest.sh
#
# Used by pi_cipher_build, claude_code_cipher_build and codex_cipher_build in
# release.yaml.  Each job sets PACKAGE and VERSION in its env, so the script is
# shared.
set -euo pipefail

url=$(.github/scripts/repo-paths.sh repository_url)
manifest="${PACKAGE:?the plugin directory}/package.json"
jq --arg v "${VERSION:?the version this run releases}" --arg u "$url" \
  '.version = $v | .repository.url = $u' \
  "$manifest" > tmp.json
mv tmp.json "$manifest"
