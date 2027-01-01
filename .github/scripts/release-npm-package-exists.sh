#!/usr/bin/env bash
set -euo pipefail

if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "release-npm-package-exists.sh takes one npm package name; usage: release-npm-package-exists.sh <npm package>" >&2
  exit 2
fi
name=$1
if answer=$(npm view --json --prefer-online "$name" name); then
  if ! jq -e --arg name "$name" '. == $name' <<< "$answer" >/dev/null 2>&1; then
    printf 'npm view %s answered %s, not the package name, so whether it exists is unknown.\n' "$name" "$answer" >&2
    exit 1
  fi
  echo true
elif jq -e '.error.code == "E404"' <<< "$answer" >/dev/null 2>&1; then
  echo false
else
  printf 'npm view %s failed, and not with E404, so whether it exists is unknown.\n' "$name" >&2
  exit 1
fi
