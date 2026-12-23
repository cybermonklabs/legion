#!/usr/bin/env bash
set -euo pipefail
usage='usage: test-intake-receiver-image.sh --file DOCKERFILE CONTEXT'
test "$#" -eq 3 || { echo "$usage" >&2; exit 2; }
test "$1" = --file || { echo "$usage" >&2; exit 2; }
dockerfile=$2
context=$3
listener=${TEST_SRCDIR:?Bazel must provide the runfiles directory}/_main/packages/envoy/cmd/listener/listener_/listener
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the test output directory}
checker=.github/scripts/check-intake-receiver-image.sh
scratch=$(mktemp -d "${TMPDIR:-${TEST_TMPDIR:?}}/intake-image-control.XXXXXXXX")
image="legion-intake-receiver:${scratch##*/}"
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
  docker image rm "$image" >/dev/null || status=1
  rm -rf "$scratch" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$out/normal" "$out/control"
test -f "$listener" && test -x "$listener" || {
  echo "test-intake-receiver-image.sh: no executable listener at $listener; the target's deps must hold //packages/envoy/cmd/listener" >&2
  exit 1
}
printf 'target: //packages/envoy/cmd/listener:listener\npath: %s\n' "$listener" > "$out/listener.txt"
sha256sum "$listener" > "$out/listener.sha256"

check_image() {
  local checked_image=$1 evidence=$2
  checker_status=0
  bash "$checker" "$checked_image" > "$evidence/checker.log" 2>&1 || checker_status=$?
  printf '%s\n' "$checker_status" > "$evidence/checker.exit"
  cat "$evidence/checker.log"
  printf 'receiver image checker exit (%s): %s\n' "$checked_image" "$checker_status"
}

docker buildx build --load --provenance=false --tag "$image" --file "$dockerfile" "$context"
check_image "$image" "$out/normal"
test "$checker_status" -eq 0

docker create --cidfile "$scratch/mutation.cid" "$image" >/dev/null
mutation_container=$(<"$scratch/mutation.cid")
docker cp -L "$listener" "$mutation_container:/usr/local/bin/envoy-listener"
docker commit "$mutation_container" > "$scratch/control.image"
control_image=$(<"$scratch/control.image")
docker image inspect "$image" "$control_image" > "$out/images.json"

docker create --cidfile "$scratch/control.cid" "$control_image" >/dev/null
control_container=$(<"$scratch/control.cid")
docker export "$control_container" | tar -t > "$out/control/files.txt"
cat "$out/control/files.txt"
docker cp "$control_container:/usr/local/bin/envoy-listener" "$scratch/envoy-listener"
cmp "$listener" "$scratch/envoy-listener"
check_image "$control_image" "$out/control"
test "$checker_status" -eq 65
grep -Fx 'receiver-image-check: unexpected Envoy binaries' "$out/control/checker.log" >/dev/null
printf 'actual-listener image control: rejected as expected\n'
