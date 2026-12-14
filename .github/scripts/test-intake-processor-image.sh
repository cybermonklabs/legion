#!/usr/bin/env bash
# Build and check the normal processor image before testing an actual-receiver image control.
set -euo pipefail
source .github/scripts/nonworker-image-source.sh
usage='usage: test-intake-processor-image.sh IMAGE_PREFIX RECEIVER --file DOCKERFILE'
image_prefix=${1:?$usage}
receiver=${2:?$usage}
test "${3:-}" = --file
dockerfile=${4:?$usage}
test "$#" -eq 4
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the test output directory}
checker=.github/scripts/check-intake-processor-image.sh
scratch=$(mktemp -d "${TMPDIR:-${TEST_TMPDIR:?}}/intake-processor-image-control.XXXXXXXX")
image="$image_prefix-${scratch##*/}"
nats_source_images=()
nats_source_context=.
cleanup() {
  local status=$? cidfile container control_image
  for cidfile in "$scratch/mutation.cid" "$scratch/control.cid"; do
    if [ -s "$cidfile" ]; then
      container=$(<"$cidfile")
      docker rm -f "$container" >/dev/null || status=1
    fi
  done
  if [ -s "$scratch/control.image" ]; then
    control_image=$(<"$scratch/control.image")
    docker image rm "$control_image" >/dev/null || status=1
  fi
  for control_image in "${nats_source_images[@]}" "$image"; do
    docker image rm "$control_image" >/dev/null || status=1
  done
  rm -rf "$scratch" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$out/normal" "$out/control"
test -f "$receiver"
test -x "$receiver"
printf 'target: //packages/envoy/cmd/intake-receiver:intake-receiver\npath: %s\n' "$receiver" > "$out/receiver.txt"
sha256sum "$receiver" > "$out/receiver.sha256"

# Each checker runs in its own shell, so capturing its exit does not disable its errexit.
check_image() {
  local checked_image=$1 evidence=$2
  checker_status=0
  bash "$checker" "$checked_image" > "$evidence/checker.log" 2>&1 || checker_status=$?
  printf '%s\n' "$checker_status" > "$evidence/checker.exit"
  cat "$evidence/checker.log"
  printf 'processor image checker exit (%s): %s\n' "$checked_image" "$checker_status"
}

# The unique tag belongs to this invocation. Never replace or remove a caller's existing tag.
nats_source_prepare "$scratch" "$out/source"
docker buildx build --load --provenance=false --tag "$image" --file "$dockerfile" "$nats_source_context"
check_image "$image" "$out/normal"
test "$checker_status" -eq 0
if [ -n "${NATS_IMAGE_SOURCE_JSON:-}" ]; then
  nats_source_inspect intake-processor "$image" "$out/source/candidate"
fi

docker create --cidfile "$scratch/mutation.cid" "$image" >/dev/null
mutation_container=$(<"$scratch/mutation.cid")
docker cp -L "$receiver" "$mutation_container:/usr/local/bin/envoy-intake-receiver"
docker commit "$mutation_container" > "$scratch/control.image"
control_image=$(<"$scratch/control.image")
docker image inspect "$image" "$control_image" > "$out/images.json"

# Read the committed image itself, not the mutation container or a fabricated rootfs list.
docker create --cidfile "$scratch/control.cid" "$control_image" >/dev/null
control_container=$(<"$scratch/control.cid")
docker export "$control_container" | tar -t > "$out/control/files.txt"
cat "$out/control/files.txt"
docker cp "$control_container:/usr/local/bin/envoy-intake-receiver" "$scratch/envoy-intake-receiver"
cmp "$receiver" "$scratch/envoy-intake-receiver"
check_image "$control_image" "$out/control"
# Only the checker's explicit inventory rejection counts. Docker and setup failures do not.
test "$checker_status" -eq 65
grep -Fx 'processor-image-check: unexpected Envoy binaries' "$out/control/checker.log" >/dev/null
printf 'actual-receiver image control: rejected as expected\n'
if [ -n "${NATS_IMAGE_SOURCE_JSON:-}" ]; then
  nats_source_upstream_control intake-processor "$image" "$dockerfile" "$out/source/upstream-control"
fi
