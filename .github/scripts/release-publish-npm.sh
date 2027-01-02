#!/usr/bin/env bash
set -euo pipefail

name=${1:?npm package}
version=${2:?npm version}
archive=${3:?packed npm tarball}
tag=$(tar -xOf "$archive" package/package.json | jq -er --arg name "$name" --arg version "$version" \
  'select(.name == $name and .version == $version) | .publishConfig.tag // "latest"')
published=false
if present=$(npm view --json --prefer-online "$name@$version" dist.integrity); then
  integrity="sha512-$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)"
  if ! jq -e --arg integrity "$integrity" '. == $integrity' <<< "$present" >/dev/null; then
    printf '%s@%s already exists on npm with different bytes.\n' "$name" "$version" >&2
    exit 1
  fi
  printf '%s@%s is already on npm.\n' "$name" "$version"
else
  jq -e '.error.code == "E404"' <<< "$present" >/dev/null
  npm publish --ignore-scripts --access public --provenance --tag "$tag" "$archive"
  published=true
fi
[[ $tag != latest ]] || exit 0

for read in {1..12}; do
  tags=$(npm view --json --prefer-online "$name" dist-tags)
  if [[ $published == false ]] || jq -e --arg tag "$tag" --arg version "$version" '.[$tag] == $version' <<< "$tags" >/dev/null; then
    break
  fi
  if [[ $read == 12 ]]; then
    printf 'npm does not show %s@%s under the dist-tag %s, so whether latest names it is unknown.\n' "$name" "$version" "$tag" >&2
    exit 1
  fi
  sleep "${RELEASE_NPM_TAG_WAIT:-5}"
done
if ! jq -e '.latest | type == "string"' <<< "$tags" >/dev/null 2>&1; then
  printf 'npm returned no dist-tag latest for %s, so whether latest names %s is unknown.\n' "$name" "$version" >&2
  exit 1
fi
if jq -e --arg version "$version" '.latest == $version' <<< "$tags" >/dev/null; then
  printf '%s@%s is held from floating updates, but the npm dist-tag latest names it.\n' "$name" "$version" >&2
  exit 1
fi
printf '%s@%s is under the npm dist-tag %s; latest is %s.\n' "$name" "$version" "$tag" "$(jq -r '.latest // "unset"' <<< "$tags")"
