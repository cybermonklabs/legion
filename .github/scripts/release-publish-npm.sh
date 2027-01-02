#!/usr/bin/env bash
set -euo pipefail

await=false
if [ "${1:-}" = --await ]; then
  await=true
  shift
fi
if [ "$#" -ne 3 ]; then
  printf 'usage: release-publish-npm.sh [--await] NAME VERSION ARCHIVE\n' >&2
  exit 2
fi
name=$1 version=$2 archive=$3 tarball=${3##*/}
tar -xOf "$archive" package/package.json | jq -e --arg name "$name" --arg version "$version" \
  '.name == $name and .version == $version' >/dev/null
integrity="sha512-$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)"

bytes() {
  jq -rs --arg integrity "$integrity" '
    if length != 1 or (.[0] | type) != "string" then "none"
    elif .[0] == $integrity then "same"
    else "other" end' <<< "$1" 2>/dev/null || echo none
}

if $await; then
  deadline=${RELEASE_NPM_AWAIT_UNTIL:-}
  if [ -z "$deadline" ]; then
    now=$(date +%s)
    deadline=$((now + 600))
  fi
  if ! [[ $deadline =~ ^[1-9][0-9]{0,11}$ ]]; then
    printf 'RELEASE_NPM_AWAIT_UNTIL must be a time in seconds since 1970, not %s.\n' "$deadline" >&2
    exit 2
  fi
  cache=$(mktemp -d)
  trap 'rm -rf -- "$cache"' EXIT
  delay=5
  while true; do
    now=$(date +%s)
    limit=$((deadline - now < 30 ? 30 : deadline - now > 60 ? 60 : deadline - now))
    status=0
    present=$(npm_config_cache="$cache" timeout "$limit" npm view --json --prefer-online "$name@$version" dist.integrity 2>/dev/null) || status=$?
    answer=none
    if [ "$status" -eq 0 ]; then answer=$(bytes "$present"); fi
    case $answer in
      same)
        printf 'npm serves %s@%s with the bytes of %s.\n' "$name" "$version" "$tarball"
        exit 0 ;;
      other)
        printf 'npm serves %s@%s with different bytes from %s.\n' "$name" "$version" "$tarball" >&2
        exit 1 ;;
    esac
    reason=$(jq -r '.error.code // empty' <<< "$present" 2>/dev/null) || :
    now=$(date +%s)
    if ((now >= deadline)); then
      printf 'npm did not serve %s@%s with the bytes of %s by %s (last answer: %s), so its GitHub release is not made.\n' \
        "$name" "$version" "$tarball" "$(date -u -d "@$deadline" +%Y-%m-%dT%H:%M:%SZ)" "${reason:-none}" >&2
      exit 1
    fi
    pause=$((deadline - now < delay ? deadline - now : delay))
    printf 'npm does not serve %s@%s yet (%s). Asking again in %s seconds.\n' "$name" "$version" "${reason:-no answer}" "$pause" >&2
    sleep "$pause"
    delay=$((delay * 2 < 30 ? delay * 2 : 30))
  done
else
  if present=$(npm view --json --prefer-online "$name@$version" dist.integrity); then
    if [ "$(bytes "$present")" != same ]; then
      printf '%s@%s already exists on npm with different bytes.\n' "$name" "$version" >&2
      exit 1
    fi
    printf '%s@%s is already on npm.\n' "$name" "$version"
    exit 0
  fi
  jq -e '.error.code == "E404"' <<< "$present" >/dev/null
  if answer=$(npm publish --ignore-scripts --access public --provenance "$archive" 2>&1); then
    printf '%s\n' "$answer"
    exit 0
  fi
  printf '%s\n' "$answer" >&2
  if grep -qx 'npm error code E409' <<< "$answer" &&
    grep -q '^npm error .*Cannot publish over previously staged version' <<< "$answer"; then
    printf 'npm already holds %s@%s from an earlier upload and is still processing it.\n' "$name" "$version" >&2
    exit 0
  fi
  if grep -q '^npm error .*cannot publish over the previously published versions' <<< "$answer"; then
    fresh=$(mktemp -d)
    trap 'rm -rf -- "$fresh"' EXIT
    if present=$(npm_config_cache="$fresh" timeout 60 npm view --json --prefer-online "$name@$version" dist.integrity 2>/dev/null) &&
      [ "$(bytes "$present")" = same ]; then
      printf 'npm began to serve %s@%s with the bytes of %s during this upload.\n' "$name" "$version" "$tarball" >&2
      exit 0
    fi
  fi
  exit 1
fi
