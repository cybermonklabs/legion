#!/usr/bin/env bash
# why: .github/ci-notes/ci-job-worker-image.md#why-the-build-keeps-the-image-its-commits-tag-already-names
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

rebuild() {
  echo "$TAG names $ref, $1: this run builds, probes and pushes its own image, and moves $TAG to it."
  exit 0
}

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
status=${attestations%%$'\n'*}
status=${status%$'\r'}
case "$read_status|$status" in
  "0|HTTP/"*" 200 "*) ;;
  *"|HTTP/"*" 404 "*) rebuild "which has no provenance attestation in $GITHUB_REPOSITORY" ;;
  *)
    cat "$error_file" >&2
    echo "::error::GitHub answered the read of the attestations of $ref with '$status' (gh's words are above), so this run cannot tell whether a run on main attested it; it builds and pushes nothing"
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
if ! version=$(jq -r '.["org.opencontainers.image.version"] // ""' <<<"$labels" 2>"$error_file"); then
  echo "::error::buildx answered the labels of $ref, which $TAG names, with no JSON object: $(head -n 1 "$error_file")"
  exit 1
fi
if [ "$version" != "$RELEASE_VERSION" ]; then
  # The label is its builder's text: %q prints a newline in it as \n, so no line of it can reach
  # the runner as a workflow command.
  printf -v shown '%q' "$version"
  rebuild "whose version label is $shown, not this release's $RELEASE_VERSION"
fi
keep ", which a run of worker-image.yaml on main attested as built from $BUILT_SHA, with this release's version label $RELEASE_VERSION"
