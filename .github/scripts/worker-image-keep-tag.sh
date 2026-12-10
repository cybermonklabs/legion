#!/usr/bin/env bash
# Reads the worker image's tag of the built commit before worker-image.yaml's build job builds, and
# keeps the image that tag already names where the build must not move the tag. The build job's
# step "Keep the image the commit's tag already names" runs it after the registry login, and the
# build step skips when it writes a digest.
# why: .github/ci-notes/ci-job-worker-image.md#why-the-build-keeps-the-image-its-commits-tag-already-names
#
# Its inputs, from the step's env:
#   IMAGE           the image repository, which the job's image step wrote to $GITHUB_ENV.
#   TAG             the tag this run pushes when it builds, $IMAGE:sha-<12 hex of BUILT_SHA> (the
#                   meta step's tags output).
#   BUILT_SHA       the commit the job builds (github.sha).
#   VERSION_LABEL   this run's org.opencontainers.image.version label (the meta step's
#                   version_label output).
#   LEGION_VERSION  optional: the caller's legion_version input, empty on every dispatch.
#   GITHUB_OUTPUT   as Actions sets it.
#
# It reads TAG's digest with the runner's `docker buildx imagetools inspect`, then the labels of
# the image that digest names, read by the digest, so a push to TAG between the two reads changes
# nothing it decides. This run is a release build when LEGION_VERSION is set and is VERSION_LABEL:
# off main the meta step leaves the label at sha-<short> whatever LEGION_VERSION says.
#   * The registry holds no TAG: it prints that this run builds, writes nothing and exits 0.
#   * A release build, and the image's version label is not VERSION_LABEL: it prints that this run
#     builds and moves the tag, writes nothing and exits 0.
#   * Any other image whose revision label is BUILT_SHA: it keeps the image. It writes
#     digest=<digest> to $GITHUB_OUTPUT, prints the tag and the digest it keeps and exits 0.
#
# It prints one ::error:: line and exits 1 when:
#   * an input other than LEGION_VERSION is empty,
#   * buildx refuses the read of TAG and its last line is not `ERROR: <TAG>: not found`, the line
#     it prints for a tag the registry does not hold (buildx's own words are printed first),
#   * buildx answers a digest that is not sha256:<64 hex>,
#   * buildx refuses the read of the image's labels (its words first), or answers no JSON object,
#   * or the image it would keep has a revision label that is not BUILT_SHA.
#
# Run from anywhere: IMAGE=... TAG=... BUILT_SHA=... VERSION_LABEL=... GITHUB_OUTPUT=...
#   .github/scripts/worker-image-keep-tag.sh
# Its tests are in worker-image-keep-tag.test.sh, which ci.yaml's test job runs.
set -euo pipefail

for input in IMAGE TAG BUILT_SHA VERSION_LABEL GITHUB_OUTPUT; do
  if [ -z "${!input:-}" ]; then
    echo "::error::worker-image-keep-tag.sh needs $input, which is empty"
    exit 1
  fi
done
LEGION_VERSION=${LEGION_VERSION:-}

error_file=$(mktemp)
trap 'rm -f -- "$error_file"' EXIT

if ! digest=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$TAG" 2>"$error_file"); then
  # No tag only on buildx's own line for a tag the registry does not hold, as the last line, for
  # this reference. A refusal of another request that ends in "404 Not Found" (a token
  # endpoint's), or a 5xx, says nothing about the tag, and reading it as no tag would move a tag a
  # release may name.
  if [ "$(tail -n 1 "$error_file")" = "ERROR: $TAG: not found" ]; then
    echo "The registry holds no $TAG: this run builds, probes and pushes it."
    exit 0
  fi
  cat "$error_file" >&2
  echo "::error::buildx cannot read $TAG (its words are above), so this run cannot tell whether the registry holds that tag; it builds and pushes nothing"
  exit 1
fi
if [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "::error::buildx answered '$digest' as the digest of $TAG, which is not sha256:<64 hex>"
  exit 1
fi

ref="$IMAGE@$digest"
if ! labels=$(docker buildx imagetools inspect --format '{{json .Image.Config.Labels}}' "$ref" 2>"$error_file"); then
  cat "$error_file" >&2
  echo "::error::buildx cannot read the labels of $ref, which $TAG names (its words are above)"
  exit 1
fi
if ! revision=$(jq -r '.["org.opencontainers.image.revision"] // ""' <<<"$labels" 2>"$error_file") ||
  ! version=$(jq -r '.["org.opencontainers.image.version"] // ""' <<<"$labels" 2>"$error_file"); then
  echo "::error::buildx answered the labels of $ref, which $TAG names, with no JSON object: $(head -n 1 "$error_file")"
  exit 1
fi

if [ -n "$LEGION_VERSION" ] && [ "$VERSION_LABEL" = "$LEGION_VERSION" ] && [ "$version" != "$VERSION_LABEL" ]; then
  echo "$TAG names $ref, whose version label is '$version', not this release's $VERSION_LABEL: this run builds, probes and pushes its own image, and moves $TAG to it."
  exit 0
fi
if [ "$revision" != "$BUILT_SHA" ]; then
  echo "::error::$TAG names $ref, whose revision label is '$revision', not the built commit $BUILT_SHA: this run keeps no image of another commit, and moves no tag"
  exit 1
fi
echo "digest=$digest" >> "$GITHUB_OUTPUT"
echo "::notice title=Worker image tag kept::$TAG already names $ref (revision label $revision, version label $version): this run keeps that image, and builds and pushes nothing"
