#!/usr/bin/env bash
# Whether an npm package exists on the registry, read by the publish job before it publishes a
# version of a package whose first version is published by hand: npm configures a trusted
# publisher only for a package that exists (npm docs, "npm trust"), and the publish job publishes
# with provenance through one, so it cannot publish a package's first version.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-npm-package-exists.sh <npm package>
#
# It prints true when the registry answers with <npm package>'s name, and false when npm answers
# E404 for it. Any other answer prints nothing and fails the script, with npm's own words on
# stderr, so a registry it could not read never reads as a package that is absent.
#
# Run from anywhere: .github/scripts/release-npm-package-exists.sh @sjawhar/pi-dispatch
# CI runs it in worker-image.yaml's publish job, at the step "Publish Pi Dispatch".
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
