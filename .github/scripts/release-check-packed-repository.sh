#!/usr/bin/env bash
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "::error::release-check-packed-repository.sh takes one package directory; usage: release-check-packed-repository.sh <package-dir>" >&2
  exit 2
fi

url=$(.github/scripts/repo-paths.sh repository_url)
tar -xzOf "$1"/*.tgz package/package.json \
  | jq -e --arg u "$url" '.repository.url == $u'
