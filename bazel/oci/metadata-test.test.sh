#!/usr/bin/env bash
# Harness for bazel/oci/metadata-test.sh, the check each oci_archive_test runs (bazel/oci/defs.bzl):
#   passed    a metadata file as build-oci-archive writes it passes, naming the image;
#   each field
#             a fixture for each way a field can be wrong fails, naming the field: a key missing,
#             a key added, keys out of order, each digest of another form, the archive's SHA-256
#             of another form, another platform, another BuildKit image, and a value that is no
#             string;
#   cannot read
#             a file that is no JSON object, and a call without its three arguments.
#
# Run from anywhere: bash bazel/oci/metadata-test.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checker=$script_dir/metadata-test.sh

# The reporter of .github/scripts/test-lib.sh, which only the harnesses of //bazel may hold.
PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    PASS=$((PASS + 1))
    echo "  ok: $1"
  else
    FAIL=$((FAIL + 1))
    echo "  FAIL: $1" >&2
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -qF -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo "$1: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ]
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

platform=linux/amd64
image=ghcr.io/cybermonklabs/legion/ci@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea
manifest=sha256:1111111111111111111111111111111111111111111111111111111111111111
config=sha256:2222222222222222222222222222222222222222222222222222222222222222
archive=3333333333333333333333333333333333333333333333333333333333333333

# fixture <name> <jq edit>: the passing metadata, as build-oci-archive writes it (keys sorted,
# indented), with the jq edit applied; echoes its path.
fixture() {
  local file=$work/$1.json
  jq -n --arg a "$archive" --arg b "$image" --arg c "$config" --arg m "$manifest" --arg p "$platform" \
    '{archive_sha256: $a, buildkit_image: $b, config_digest: $c, manifest_digest: $m, platform: $p}' |
    jq "$2" > "$file"
  echo "$file"
}

# run <file> [<platform> <image>]: runs the check, setting out (stdout and stderr) and status.
run() {
  set +e
  out=$("$checker" "$1" "${2-$platform}" "${3-$image}" 2>&1)
  status=$?
  set -e
}

echo "passed"
run "$(fixture passed .)"
check "a metadata file of the five fields passes" "$(is "$status" 0)"
check "it names the image" "$(contains "$out" "names a linux/amd64 image built on $image: manifest $manifest")"

echo "each field"
# name | jq edit | the failure it must name
while IFS='|' read -r name edit want; do
  run "$(fixture "$name" "$edit")"
  check "$name fails" "$(is "$status" 1)"
  check "$name names its fault" "$(contains "$out" "$want")"
done <<'CASES'
missing_key|del(.config_digest)|want exactly 'archive_sha256 buildkit_image config_digest manifest_digest platform'
extra_key|. + {builder_host: "runner-1"}|its keys are 'archive_sha256 buildkit_image config_digest manifest_digest platform builder_host'
unsorted|{platform, archive_sha256, buildkit_image, config_digest, manifest_digest}|are not in sorted order
manifest_digest|.manifest_digest = "sha256:abc"|manifest_digest is 'sha256:abc'; want sha256:<64 lower-case hex>
manifest_digest_upper|.manifest_digest = "sha256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"|manifest_digest is 'sha256:AAAA
config_digest|.config_digest = "1111111111111111111111111111111111111111111111111111111111111111"|config_digest is '1111111111111111111111111111111111111111111111111111111111111111'; want sha256:
archive_sha256|.archive_sha256 = ("sha256:" + .archive_sha256)|archive_sha256 is 'sha256:3333
platform|.platform = "linux/arm64"|platform is 'linux/arm64'; want 'linux/amd64'
buildkit_image|.buildkit_image = "moby/buildkit:buildx-stable-1"|buildkit_image is 'moby/buildkit:buildx-stable-1'; want 'ghcr.io/cybermonklabs/legion/ci@sha256:cec9f139
not_a_string|.archive_sha256 = 3|archive_sha256 is missing or no string
CASES

# The platform and the image are the test's arguments, not constants of the check.
run "$(fixture passed_arm '.platform = "linux/arm64"')" linux/arm64
check "the platform the test names is the one held" "$(is "$status" 0)"
run "$(fixture other_image .)" "$platform" "${image%?}0"
check "another image the test names fails" "$(is "$status" 1)"
check "and names both images" "$(contains "$out" "buildkit_image is '$image'; want '${image%?}0'")"

echo "cannot read"
printf '["archive_sha256"]\n' > "$work/array.json"
run "$work/array.json"
check "a file that is no JSON object fails" "$(is "$status" 1)"
check "it says so" "$(contains "$out" "is no JSON object")"
run "$work/absent.json"
check "an absent file fails" "$(is "$status" 1)"
set +e
out=$("$checker" "$work/passed.json" 2>&1)
status=$?
set -e
check "a call without its three arguments is a usage error" "$(is "$status" 2)"

summary "metadata-test.sh passes the metadata build-oci-archive writes and fails each field of another form"
