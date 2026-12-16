#!/usr/bin/env bash
# The test of an oci_archive that CI selects (bazel/oci/defs.bzl, oci_archive_test): it holds the
# archive's metadata, an output of the same action, to its form, and reads nothing else, so a hit
# of the action serves the test with no archive downloaded. It fails, naming each field, unless:
#   - the keys are exactly archive_sha256, buildkit_image, config_digest, manifest_digest and
#     platform, each a string;
#   - manifest_digest and config_digest are sha256:<64 hex>, and archive_sha256 is 64 hex;
#   - platform is the platform the test names, and buildkit_image the BuildKit image it names.
#
# Usage: bazel/oci/metadata-test.sh <metadata.json> <platform> <buildkit image>
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "usage: metadata-test.sh <metadata.json> <platform> <buildkit image>" >&2
  exit 2
fi
metadata=$1 platform=$2 image=$3

if ! jq -e 'type == "object"' "$metadata" > /dev/null 2>&1; then
  echo "metadata-test: $metadata is no JSON object" >&2
  exit 1
fi

failures=0
fail() {
  echo "metadata-test: $metadata: $*" >&2
  failures=$((failures + 1))
}

keys=$(jq -r 'keys_unsorted | join(" ")' "$metadata")
want="archive_sha256 buildkit_image config_digest manifest_digest platform"
if [ "$(jq -r 'keys | join(" ")' "$metadata")" != "$want" ]; then
  fail "its keys are '$keys'; want exactly '$want'"
fi
if [ "$keys" != "$want" ]; then
  fail "its keys '$keys' are not in sorted order"
fi
# value <key>: the key's value when it is a string; exit status 1 otherwise.
value() {
  jq -er --arg key "$1" '.[$key] | strings' "$metadata" 2> /dev/null
}
# matches <key> <regex> <want> and equals <key> <want>: each fails, naming the key, its value and
# what it should be, unless the key's value is a string of that form.
matches() {
  local got
  if ! got=$(value "$1"); then
    fail "$1 is missing or no string"
  elif ! [[ $got =~ $2 ]]; then
    fail "$1 is '$got'; want $3"
  fi
}
equals() {
  local got
  if ! got=$(value "$1"); then
    fail "$1 is missing or no string"
  elif [ "$got" != "$2" ]; then
    fail "$1 is '$got'; want '$2'"
  fi
}

matches manifest_digest '^sha256:[0-9a-f]{64}$' "sha256:<64 lower-case hex>"
matches config_digest '^sha256:[0-9a-f]{64}$' "sha256:<64 lower-case hex>"
matches archive_sha256 '^[0-9a-f]{64}$' "64 lower-case hex"
equals platform "$platform"
equals buildkit_image "$image"

if [ "$failures" -gt 0 ]; then
  exit 1
fi
echo "metadata-test: $metadata names a $platform image built on $image: manifest $(jq -r .manifest_digest "$metadata"), archive sha256 $(jq -r .archive_sha256 "$metadata")"
