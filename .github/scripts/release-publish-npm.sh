#!/usr/bin/env bash
set -euo pipefail

name=${1:?npm package}
version=${2:?npm version}
archive=${3:?packed npm tarball}
[[ $# == 3 && -f $archive && ! -L $archive && -s $archive ]] || {
  echo 'Expected exactly one regular npm archive.' >&2
  exit 1
}
if [[ $name == @sjawhar/pi-dispatch ]]; then
  digest=$(sha256sum < "$archive")
  [[ ${digest%% *} == "${PACKAGE_DIGEST:?frozen package digest}" ]] || {
    echo 'The Pi Dispatch archive differs from its build.' >&2
    exit 1
  }
fi
tar -xOf "$archive" package/package.json | jq -se --arg name "$name" --arg version "$version" \
  'length == 1 and (.[0] | .name == $name and .version == $version)' >/dev/null
if present=$(env -u GH_TOKEN -u GITHUB_TOKEN npm view --json --prefer-online "$name@$version" dist.integrity); then
  integrity="sha512-$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)"
  if ! jq -se --arg integrity "$integrity" '. == [$integrity]' <<< "$present" >/dev/null; then
    printf '%s@%s already exists on npm with different bytes.\n' "$name" "$version" >&2
    exit 1
  fi
  printf '%s@%s is already on npm.\n' "$name" "$version"
  exit 0
fi
jq -se 'length == 1 and .[0].error.code == "E404"' <<< "$present" >/dev/null
if [[ -v PACKAGE_TAG_OBJECT ]]; then
  case $name in
    @sjawhar/pi-envoy|@sjawhar/pi-legion|@sjawhar/pi-dispatch|@sjawhar/claude-envoy|@sjawhar/codex-envoy|@sjawhar/pi-cipher|@sjawhar/claude-code-cipher|@sjawhar/codex-cipher|@sjawhar/claude-code-dispatch|@sjawhar/codex-dispatch) prefix=${name##*/}-v ;;
    *) echo 'Expected a package covered by the release reservation.' >&2; exit 1 ;;
  esac
  script_dir=$(dirname -- "${BASH_SOURCE[0]}")
  test "$("$script_dir/release-current-source.sh" "$prefix" --tag "$prefix$version" \
    --tag-object "$PACKAGE_TAG_OBJECT" --shared-freshness)" = current=true || {
    echo "::error::$name@$version no longer has a current reservation." >&2
    exit 1
  }
fi
env -u GH_TOKEN -u GITHUB_TOKEN npm publish --ignore-scripts --access public --provenance "$archive"
