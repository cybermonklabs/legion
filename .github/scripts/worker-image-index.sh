#!/usr/bin/env bash
# Makes the worker image's index of the two images worker-image.yaml's legs pushed by digest, one
# linux/amd64 and one linux/arm64, tags it with the commit's tag, and reads it back before the build
# job records it. The build job runs it once the kept step has kept nothing.
# why: .github/ci-notes/ci-job-worker-image.md#why-each-architecture-builds-on-a-runner-of-its-own
#
# Its inputs, from the step's env:
#   IMAGE          the image repository, which the job's image step wrote to $GITHUB_ENV.
#   TAG            the tag the index takes, $IMAGE:sha-<12 hex of the built commit> (the meta step's
#                  tags output).
#   RUNNER_TEMP    as Actions sets it: $RUNNER_TEMP/digests holds digest-amd64 and digest-arm64,
#                  each leg's artifact, one sha256:<64 hex> line each.
#   GITHUB_OUTPUT  as Actions sets it.
#
# It writes digest=<the index's digest> to $GITHUB_OUTPUT and prints the index and its two images.
# It prints one ::error:: line and exits 1, having pushed nothing, when an input is empty or a
# leg's file is missing or holds no sha256:<64 hex>; and, having pushed, when buildx reports no
# sha256:<64 hex> digest for the index, or the index read back by that digest is not exactly the
# two images, each under its own platform, in which case the job records nothing.
#
# Run from anywhere: IMAGE=... TAG=... RUNNER_TEMP=... GITHUB_OUTPUT=...
#   .github/scripts/worker-image-index.sh
# Its tests are in worker-image-index.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail

for input in IMAGE TAG RUNNER_TEMP GITHUB_OUTPUT; do
  if [ -z "${!input:-}" ]; then
    echo "::error::worker-image-index.sh needs $input, which is empty"
    exit 1
  fi
done

sources=()
declare -A child
for arch in amd64 arm64; do
  file="$RUNNER_TEMP/digests/digest-$arch"
  if [ ! -f "$file" ]; then
    echo "::error::no digest of the linux/$arch image: the leg's artifact left no $file"
    exit 1
  fi
  digest=$(<"$file")
  if [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
    echo "::error::$file holds '$digest', which is no sha256:<64 hex> digest of the linux/$arch image"
    exit 1
  fi
  child[$arch]=$digest
  sources+=("$IMAGE@$digest")
done

metadata="$RUNNER_TEMP/index-metadata.json"
if ! docker buildx imagetools create --metadata-file "$metadata" --tag "$TAG" "${sources[@]}"; then
  echo "::error::buildx imagetools create did not push the index of ${sources[*]} as $TAG (its words are above)"
  exit 1
fi
index=$(jq -r '."containerimage.descriptor".digest // ""' "$metadata" 2>/dev/null || true)
if [[ ! $index =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "::error::buildx imagetools create reported '$index' as the digest of $TAG, which is no sha256:<64 hex>"
  exit 1
fi

# Read back by digest, so a push to the tag meanwhile changes nothing read here.
if ! raw=$(docker buildx imagetools inspect --raw "$IMAGE@$index"); then
  echo "::error::buildx cannot read back $IMAGE@$index, the index just pushed as $TAG (its words are above)"
  exit 1
fi
if ! manifests=$(jq -r '.manifests[] | "\(.platform.os)/\(.platform.architecture) \(.digest)"' <<<"$raw" | LC_ALL=C sort); then
  echo "::error::$IMAGE@$index, the index just pushed as $TAG, reads back as no image index"
  exit 1
fi
want=$(printf 'linux/amd64 %s\nlinux/arm64 %s' "${child[amd64]}" "${child[arm64]}")
if [ "$manifests" != "$want" ]; then
  echo "::error::$IMAGE@$index, the index just pushed as $TAG, lists"
  printf '%s\n' "$manifests"
  echo "where the legs pushed"
  printf '%s\n' "$want"
  exit 1
fi

echo "digest=$index" >> "$GITHUB_OUTPUT"
echo "$TAG is $IMAGE@$index, the index of linux/amd64 $IMAGE@${child[amd64]} and linux/arm64 $IMAGE@${child[arm64]}"
