#!/usr/bin/env bash
set -euo pipefail
source .github/scripts/nonworker-image-source.sh
usage='usage: build-nonworker-image.sh {envoy|held-port|merge-window} IMAGE --file DOCKERFILE'
if [ "$#" -ne 4 ] || [ "${3:-}" != --file ]; then
  printf '%s\n' "$usage" >&2
  exit 64
fi
surface=$1
image=$2
dockerfile=$4
build_args=()
case "$surface" in
  envoy | merge-window) ;;
  held-port) build_args=(--build-arg "BASE=${ENVOY_SMOKE_IMAGE:?}") ;;
  *) printf '%s\n' "$usage" >&2; exit 64 ;;
esac
if [ -z "${NATS_IMAGE_SOURCE_JSON:-}" ]; then
  exec docker buildx build --load --provenance=false "${build_args[@]}" --tag "$image" --file "$dockerfile" .
fi
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the test output directory}/source
scratch=$(mktemp -d "${TMPDIR:-${TEST_TMPDIR:?}}/nonworker-image-source.XXXXXXXX")
nats_source_images=()
nats_source_context=.
cleanup() {
  local status=$? owned_image
  for owned_image in "${nats_source_images[@]}"; do
    docker image rm "$owned_image" >/dev/null || status=1
  done
  rm -rf "$scratch" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
nats_source_prepare "$scratch" "$out"
docker buildx build --load --provenance=false "${build_args[@]}" --tag "$image" --file "$dockerfile" "$nats_source_context"
nats_source_inspect "$surface" "$image" "$out/candidate"
if [ "$surface" = envoy ]; then
  compose_image="legion-envoy-compose:${scratch##*/}"
  nats_source_images+=("$compose_image")
  docker buildx build --load --provenance=false --tag "$compose_image" \
    --file packages/envoy/deploy/compose/buckets.Dockerfile "$nats_source_context"
  nats_source_inspect compose "$compose_image" "$out/compose"
fi
