#!/usr/bin/env bash
# Reads the worker image's commit tag before worker-image.yaml's build job builds. Non-release
# runs keep any image it names. A release keeps it only when main attested it for this commit
# and its version label matches this release. The step runs after the registry login; the build
# skips when it writes a digest, and the keeping run attests nothing.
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
# It reads TAG's digest with the runner's `docker buildx imagetools inspect`.
#   * The registry holds no TAG: it prints that this run builds, writes nothing and exits 0.
#   * A non-release run keeps the digest without reading attestations or labels.
#   * A release reads the digest's provenance attestations in GITHUB_REPOSITORY, verifies them
#     under the consumers' terms with BUILT_SHA as the source digest, and reads its version label.
#     No passing attestation or a version other than RELEASE_VERSION means it builds and moves
#     the tag: it writes nothing and exits 0.
#   * Where it keeps the image, it writes digest=<digest> and kept=true to $GITHUB_OUTPUT, prints
#     the tag and digest it keeps and exits 0. All reads after the tag read name that digest.
#
# It prints one ::error:: line, after the words of the tool that refused where one did, and exits
# 1 when:
#   * an input other than RELEASE_VERSION is empty,
#   * buildx refuses the read of TAG and its last line is not `ERROR: <TAG>: not found`, the line
#     it prints for a tag the registry does not hold,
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
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

for input in IMAGE TAG BUILT_SHA GITHUB_REPOSITORY GITHUB_SERVER_URL GITHUB_OUTPUT; do
  if [ -z "${!input:-}" ]; then
    { printf '%s' "worker-image-keep-tag.sh needs $input, which is empty" | ci_log_command error || exit "$?"; }
    exit 1
  fi
done
RELEASE_VERSION=${RELEASE_VERSION:-}

error_file=$(mktemp)
answer_file=$(mktemp)
trap 'rm -f -- "$error_file" "$answer_file"' EXIT

# rebuild <why>: prints that this run builds its own image and moves TAG to it, and why, and exits 0.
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
  ci_log_guard cat "$error_file"
  { printf '%s' "buildx cannot read $TAG (its words are above), so this run cannot tell whether the registry holds that tag; it builds and pushes nothing" | ci_log_command error || exit "$?"; }
  exit 1
fi
if [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
  { printf '%s' "buildx answered '$(ci_log_first_line <<<"$digest")' as the digest of $TAG, which is not sha256:<64 hex>" | ci_log_command error || exit "$?"; }
  exit 1
fi
ref="$IMAGE@$digest"

# Only a release's own build may replace an existing tag. Keeping an image never signs it as
# this run's build, even where no attestation of it exists yet.
keep() {
  printf 'digest=%s\nkept=true\n' "$digest" >> "$GITHUB_OUTPUT"
  { printf '%s' "$TAG already names $ref$1: this run keeps that image, and builds and pushes nothing" | ci_log_command notice 'title=Worker image tag kept' || exit "$?"; }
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
    ci_log_guard cat "$error_file"
    { printf '%s' "GitHub answered the read of the attestations of $ref with '$(ci_log_first_line <<<"$status")' (gh's words are above), so this run cannot tell whether a run on main attested it; it builds and pushes nothing" | ci_log_command error || exit "$?"; }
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
  --source-ref refs/heads/main --deny-self-hosted-runners >"$answer_file" 2>"$error_file"; then
  ci_log_guard cat "$answer_file" "$error_file"
  if [[ $(tail -n 1 "$error_file") =~ $not_attested ]]; then
    rebuild "which no run of worker-image.yaml on main attested as built from $BUILT_SHA (gh's words are above)"
  fi
  { printf '%s' "gh cannot verify the attestations of $ref (its words are above), so this run cannot tell whether a run on main attested it; it builds and pushes nothing" | ci_log_command error || exit "$?"; }
  exit 1
fi
ci_log_guard cat "$answer_file"

if ! labels=$(docker buildx imagetools inspect --format '{{json .Image.Config.Labels}}' "$ref" 2>"$error_file"); then
  ci_log_guard cat "$error_file"
  { printf '%s' "buildx cannot read the labels of $ref, which $TAG names (its words are above)" | ci_log_command error || exit "$?"; }
  exit 1
fi
if ! version=$(jq -r '.["org.opencontainers.image.version"] // ""' <<<"$labels" 2>"$error_file"); then
  { printf '%s' "buildx answered the labels of $ref, which $TAG names, with no JSON object: $(ci_log_first_line "$error_file")" | ci_log_command error || exit "$?"; }
  exit 1
fi
if [ "$version" != "$RELEASE_VERSION" ]; then
  # The label is its builder's text, read from the registry, so it reaches the log only inside a
  # stop-commands block, where the runner acts on no line of it; %q shows a control character in
  # it as an escape.
  ci_log_guard printf 'The version label of %s is %q.\n' "$ref" "$version"
  rebuild "whose version label (above) is not this release's $RELEASE_VERSION"
fi
keep ", which a run of worker-image.yaml on main attested as built from $BUILT_SHA, with this release's version label $RELEASE_VERSION"
