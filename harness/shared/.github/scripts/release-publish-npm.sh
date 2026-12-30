#!/usr/bin/env bash
set -euo pipefail

name=${1:?npm package}
version=${2:?npm version}
archive=${3:?packed npm tarball}
tar -xOf "$archive" package/package.json | jq -e --arg name "$name" --arg version "$version" \
  '.name == $name and .version == $version' >/dev/null
if present=$(npm view --json --prefer-online "$name@$version" dist.integrity); then
  integrity="sha512-$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)"
  if ! jq -e --arg integrity "$integrity" '. == $integrity' <<< "$present" >/dev/null; then
    printf '%s@%s already exists on npm with different bytes.\n' "$name" "$version" >&2
    exit 1
  fi
  printf '%s@%s is already on npm.\n' "$name" "$version"
  exit 0
fi
jq -e '.error.code == "E404"' <<< "$present" >/dev/null
npm publish --ignore-scripts --access public --provenance "$archive"
