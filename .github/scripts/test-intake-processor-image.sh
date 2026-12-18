#!/usr/bin/env bash
# Build and check the normal processor image before testing an actual-receiver image control.
# //packages/envoy:intake_processor_image_{arm64,amd64} run it from the checkout; the receiver is in
# their runfiles (intake_processor_image_check), where rules_go puts a go_binary at <name>_/<name>.
set -euo pipefail
usage='usage: test-intake-processor-image.sh --file DOCKERFILE CONTEXT'
test "$#" -eq 3 || { echo "$usage" >&2; exit 2; }
test "$1" = --file || { echo "$usage" >&2; exit 2; }
dockerfile=$2
context=$3
receiver=${TEST_SRCDIR:?Bazel must provide the runfiles directory}/_main/packages/envoy/cmd/intake-receiver/intake-receiver_/intake-receiver
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the test output directory}
checker=.github/scripts/check-intake-processor-image.sh
scratch=$(mktemp -d "${TMPDIR:-${TEST_TMPDIR:?}}/intake-processor-image-control.XXXXXXXX")
image="legion-intake-processor:${scratch##*/}"
image_built=0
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
  if [ "$image_built" -eq 1 ]; then
    docker image rm "$image" >/dev/null || status=1
  fi
  rm -rf "$scratch" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$out/normal" "$out/control"
test -f "$receiver" && test -x "$receiver" || {
  echo "test-intake-processor-image.sh: no executable receiver at $receiver; the target's deps must hold //packages/envoy/cmd/intake-receiver" >&2
  exit 1
}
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
docker buildx build --load --provenance=false --tag "$image" --file "$dockerfile" "$context"
image_built=1
check_image "$image" "$out/normal"
test "$checker_status" -eq 0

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
