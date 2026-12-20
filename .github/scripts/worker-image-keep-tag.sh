#!/usr/bin/env bash
# Reads the worker image's commit tag before worker-image.yaml's build job builds. Non-release
# runs keep any image it names. A release keeps it only when main attested it for this commit
# and its version and revision labels are this release's and this commit. The step runs after the
# registry login; the build skips when it writes a digest, and the keeping run attests nothing.
# A tag cannot say which run pushed the image under it, since every run of the workflow can push
# there; only main's attestation says a run on main built it.
#
# Its inputs, from the step's env:
#   IMAGE            the image repository, which the job's image step wrote to $GITHUB_ENV.
#   TAG              the tag this run pushes when it builds, $IMAGE:sha-<12 hex of BUILT_SHA> (the
#                    meta step's tags output).
#   BUILT_SHA        the commit the job builds (github.sha), all 40 hex digits.
#   RELEASE_VERSION  optional: the legion version this run releases (the meta step's
#                    release_version output), empty on every run that is no release build.
#   GH_TOKEN         the job's token, for gh; it holds attestations: read.
#   GITHUB_REPOSITORY, GITHUB_SERVER_URL, GITHUB_OUTPUT  as Actions sets them.
#
# It reads TAG's digest with the runner's `docker buildx imagetools inspect`. A release build
# reads $IMAGE:$RELEASE_VERSION first and, where the registry holds that tag, takes it as TAG.
#   * The registry holds no TAG: it prints that this run builds, writes nothing and exits 0.
#   * A non-release run keeps the digest without reading attestations or labels.
#   * A release reads the digest's provenance attestations in GITHUB_REPOSITORY, verifies them
#     under the consumers' terms with BUILT_SHA as the source digest, and reads its version and
#     revision labels. No passing attestation, a version other than RELEASE_VERSION or a revision
#     other than BUILT_SHA means it builds, pushes the commit's tag, the one tag the build pushes,
#     writes nothing and exits 0. That holds where TAG was the release's version tag too: that tag
#     stays until worker_image_release moves it, onto a digest whose attestation it verified.
#   * Where it keeps the image, it writes digest=<digest> and kept=true to $GITHUB_OUTPUT, prints
#     the tag and digest it keeps and exits 0. All reads after the tag read name that digest.
#
# It prints one ::error:: line, after the words of the tool that refused where one did, and exits
# 1 when:
#   * an input other than RELEASE_VERSION is empty,
#   * buildx refuses the read of TAG, or of a release's version tag, and its last line is not
#     `ERROR: <tag>: not found`, the line it prints for a tag the registry does not hold,
#   * buildx answers a digest that is not sha256:<64 hex>,
#   * on a release build, GitHub answers the attestations read with neither 200 nor 404, or gh
#     gets no answer,
#   * on a release build, gh's verify fails with any last line but the three below that say no
#     attestation passes,
#   * or, on a release build, buildx refuses the read of the image's labels or answers no JSON
#     object.
#
# Run from anywhere: IMAGE=... TAG=... BUILT_SHA=... GH_TOKEN=... GITHUB_REPOSITORY=...
#   GITHUB_SERVER_URL=... GITHUB_OUTPUT=... .github/scripts/worker-image-keep-tag.sh
# Its tests are in worker-image-keep-tag.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail

for input in IMAGE TAG BUILT_SHA GITHUB_REPOSITORY GITHUB_SERVER_URL GITHUB_OUTPUT; do
  if [ -z "${!input:-}" ]; then
    echo "::error::worker-image-keep-tag.sh needs $input, which is empty"
    exit 1
  fi
done
RELEASE_VERSION=${RELEASE_VERSION:-}

error_file=$(mktemp)
trap 'rm -f -- "$error_file"' EXIT

# rebuild <why>: prints that this run builds its own image and moves the commit's tag to it, and
# why, and exits 0. Where TAG was the release's version tag it says that tag is not moved here: the
# build pushes the commit's tag alone, and only worker_image_release moves the version tag, onto a
# digest whose attestation it verified.
rebuild() {
  local version_tag=''
  [ "$TAG" != "$IMAGE:$RELEASE_VERSION" ] ||
    version_tag=" The release's version tag is moved only by worker_image_release, on a digest whose attestation it verified."
  echo "$TAG names $ref, $1: this run builds, probes and pushes its own image, and moves the commit's tag to it.$version_tag"
  exit 0
}

# read_digest <tag>: sets digest to what the registry's <tag> names and returns 0, or returns 1 where
# the registry holds no such tag. No tag only on buildx's own line for a tag the registry does not
# hold, as the last line, for this reference. A refusal of another request that ends in "404 Not
# Found" (a token endpoint's), or a 5xx, says nothing about the tag, and reading it as no tag would
# move a tag a release may name, so it fails the job.
read_digest() {
  if digest=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$1" 2>"$error_file"); then
    return 0
  fi
  if [ "$(tail -n 1 "$error_file")" = "ERROR: $1: not found" ]; then
    return 1
  fi
  cat "$error_file" >&2
  echo "::error::buildx cannot read $1 (its words are above), so this run cannot tell whether the registry holds that tag; it builds and pushes nothing"
  exit 1
}

# A release reads first the tag of its own version, which only release.yaml's worker_image_release
# writes, and only on a digest whose attestation it verified: where the registry holds it, a
# re-run of the release keeps the image the release already names, whatever the commit's tag names
# since. Only where it holds none does the release read the commit's tag.
if [ -n "$RELEASE_VERSION" ] && read_digest "$IMAGE:$RELEASE_VERSION"; then
  TAG="$IMAGE:$RELEASE_VERSION"
elif ! read_digest "$TAG"; then
  echo "The registry holds no $TAG: this run builds, probes and pushes it."
  exit 0
fi
if [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "::error::buildx answered '$digest' as the digest of $TAG, which is not sha256:<64 hex>"
  exit 1
fi
ref="$IMAGE@$digest"

# Only a release's own build may replace an existing tag. Keeping an image never signs it as
# this run's build, even where no attestation of it exists yet.
keep() {
  printf 'digest=%s\nkept=true\n' "$digest" >> "$GITHUB_OUTPUT"
  echo "::notice title=Worker image tag kept::$TAG already names $ref$1: this run keeps that image, and builds and pushes nothing"
  exit 0
}
if [ -z "$RELEASE_VERSION" ]; then
  keep ""
fi

# The read gh's verify makes first, with its default predicate type, so GitHub's 404 here, which
# it answers for a digest it holds no such attestation of, is the 404 that read would get. gh's
# verify passes that 404 on as it passes any refused read (cli/cli v2.106.0,
# pkg/cmd/attestation/api/client.go getAttestations), so the HTTP status line, not gh's words,
# tells "none" apart from a read that failed.
if attestations=$(gh api --method GET --include "repos/$GITHUB_REPOSITORY/attestations/$digest" \
  -f per_page=1 -f predicate_type=https://slsa.dev/provenance/v1 2>"$error_file"); then
  read_status=0
else
  read_status=$?
fi
status=$(awk 'NR == 1 && $1 ~ /^HTTP\// { print $2; exit }' <<<"$attestations") ||
  status=''
case "$read_status|$status" in
  0\|200) ;;
  *\|404) rebuild "which has no provenance attestation in $GITHUB_REPOSITORY" ;;
  *)
    cat "$error_file" >&2
    echo "::error::GitHub answered the read of the attestations of $ref with status '${status:-none}' (gh's words are above), so this run cannot tell whether a run on main attested it; it builds and pushes nothing"
    exit 1
    ;;
esac

# gh's last line when GitHub holds attestations of the image and none passes these terms, at the gh
# the ubuntu-24.04 runner ships, cli/cli v2.106.0, under pkg/cmd/attestation (verify/verify.go
# prefixes `Error: `, and gh prints nothing before it with no terminal):
#   `Error: no attestations found`: none of them was made by a user (api/client.go
#     getAttestations);
#   `Error: verifying with issuer "<org>"`: Sigstore refused every one under the signer
#     --cert-identity names and the runner --deny-self-hosted-runners requires
#     (verification/sigstore.go);
#   `Error: expected <field> to be <want>, got <have>`: every one Sigstore accepted names another
#     repository, OIDC issuer, --source-digest or --source-ref (verification/extensions.go).
# Any other line says nothing about the image: a refused read, a trust root gh could not fetch
# ("public good verifier is not available"), or no gh. Building on it could move a tag a release
# names, so it fails the job, and so does a later gh that words the three otherwise.
not_attested='^Error: (no attestations found|verifying with issuer "[^"]*"|expected (SourceRepositoryOwnerURI|SourceRepositoryURI|Issuer|SourceRepositoryDigest|SourceRepositoryRef) to be .*, got .*)$'
# The consumers' terms (docs/kubernetes.md, "Pin by digest, never by tag"), as release.yaml's
# worker_image_release verifies a digest before it names it, with BUILT_SHA as the source digest.
if ! gh attestation verify "oci://$ref" --repo "$GITHUB_REPOSITORY" --source-digest "$BUILT_SHA" \
  --cert-identity "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/.github/workflows/worker-image.yaml@refs/heads/main" \
  --source-ref refs/heads/main --deny-self-hosted-runners 2>"$error_file"; then
  cat "$error_file" >&2
  if [[ $(tail -n 1 "$error_file") =~ $not_attested ]]; then
    rebuild "which no run of worker-image.yaml on main attested as built from $BUILT_SHA (gh's words are above)"
  fi
  echo "::error::gh cannot verify the attestations of $ref (its words are above), so this run cannot tell whether a run on main attested it; it builds and pushes nothing"
  exit 1
fi

if ! labels=$(docker buildx imagetools inspect --format '{{json .Image.Config.Labels}}' "$ref" 2>"$error_file"); then
  cat "$error_file" >&2
  echo "::error::buildx cannot read the labels of $ref, which $TAG names (its words are above)"
  exit 1
fi
# The labels must be a JSON object (or null, an image with none); anything else is no answer.
jq -e 'type == "object" or . == null' <<<"$labels" > /dev/null 2>"$error_file" || {
  echo "::error::buildx answered the labels of $ref, which $TAG names, with no JSON object: $(head -n 1 "$error_file")"
  exit 1
}
# label_is <key> <want>: true where that label is exactly want, compared inside jq as version-tag
# and worker_image_named compare it. A shell variable cannot hold a NUL byte and a substitution
# drops trailing newlines, so a label that differs from the release's only by one of those would
# read as equal there, be kept here, and be refused by version-tag on every re-run.
label_is() { jq -e --arg key "org.opencontainers.image.$1" --arg want "$2" '.[$key] == $want' <<<"$labels" > /dev/null 2>&1; }
# shown_label <key>: that label as JSON, so no line of its builder's text can reach the runner as
# a workflow command, and a NUL byte or a newline in it shows.
shown_label() { jq -c --arg key "org.opencontainers.image.$1" '.[$key]' <<<"$labels" 2>/dev/null || echo unreadable; }
if ! label_is version "$RELEASE_VERSION"; then
  rebuild "whose version label is $(shown_label version), not this release's $RELEASE_VERSION"
fi
# The revision label too, as worker_image_named reads it: a label of another commit says the image
# is not this build's, whatever its attestation.
if ! label_is revision "$BUILT_SHA"; then
  rebuild "whose revision label is $(shown_label revision), not this build's commit $BUILT_SHA"
fi
keep ", which a run of worker-image.yaml on main attested as built from $BUILT_SHA, with this release's version label $RELEASE_VERSION and this commit's revision label"
