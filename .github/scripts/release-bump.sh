#!/usr/bin/env bash
set -euo pipefail

usage='usage: release-bump.sh <prev-version> <range> [--patch-path <path>]... [-- <paths...>]'
prev_version=${1:?$usage}
range=${2:?commit range (e.g. tag..HEAD, or HEAD for full history)}
if ! [[ $prev_version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf -v shown_version '%q' "$prev_version"
  printf -v shown_range '%q' "$range"
  echo "::error::release-bump.sh: previous version $shown_version (range $shown_range) is not a plain X.Y.Z version; refusing it" >&2
  exit 2
fi
shift 2

patch_paths=()
while [ $# -gt 0 ] && [ "$1" != "--" ]; do
  case $1 in
    --patch-path)
      if [ $# -lt 2 ] || [ -z "$2" ] || [ "$2" = "--" ]; then
        echo "release-bump.sh: --patch-path needs a path; $usage" >&2
        exit 2
      fi
      patch_paths+=("$2")
      shift 2
      ;;
    *) echo "release-bump.sh: unknown argument '$1'; $usage" >&2; exit 2 ;;
  esac
done
for patch_path in "${patch_paths[@]}"; do
  if [ $# -gt 1 ] && ! grep -qxF -- "$patch_path" <<< "$(printf '%s\n' "${@:2}")"; then
    echo "release-bump.sh: --patch-path $patch_path is not one of the paths after --, so no commit touching it is read" >&2
    exit 2
  fi
done

touching=$(git rev-list -n 1 "$range" "$@")
if [ -z "$touching" ]; then
  echo "empty"
  exit 0
fi
messages=$(git log "$range" --format='%s%n%b' "$@" | sed -E 's/^[*-] +//')

bump=none
while IFS= read -r msg; do
  if grep -qE '^[a-z]+(\(.+\))?!:|^BREAKING[- ]CHANGE:' <<< "$msg"; then
    bump=major
    break
  elif grep -qE '^feat(\(.+\))?:' <<< "$msg"; then
    bump=minor
  elif grep -qE '^(fix|refactor|perf)(\(.+\))?:' <<< "$msg"; then
    [ "$bump" = none ] && bump="patch"
  fi
done <<< "$messages"

if [ "$bump" = none ] && [ ${#patch_paths[@]} -gt 0 ]; then
  patch_commit=$(git log -1 "$range" --format=%H -- "${patch_paths[@]}") || {
    echo "::error::release-bump.sh: reading the commits in $range that touch a --patch-path failed, so whether one bumps the patch version is unknown; refusing to answer none" >&2
    exit 1
  }
  [ -z "$patch_commit" ] || bump="patch"
fi

if [ "$bump" = none ]; then
  echo "none"
  exit 0
fi

IFS='.' read -r major minor patch <<< "$prev_version"
case "$bump" in
  major) major=$((major + 1)); minor=0; patch=0 ;;
  minor) minor=$((minor + 1)); patch=0 ;;
  patch) patch=$((patch + 1)) ;;
esac
echo "${major}.${minor}.${patch}"
