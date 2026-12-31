#!/usr/bin/env bash
set -euo pipefail

ref=${1:?image with version tag}
signer=${2:?release signer workflow}
expected=${3:-}
allow_unsigned=${4:-}
errors=$(mktemp)
trap 'rm -f -- "$errors"' EXIT
if digest=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$ref" 2>"$errors"); then
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]
  if [ -n "$expected" ] && [ "$digest" != "$expected" ]; then
    printf '%s holds digest %s; expected %s.\n' "$ref" "$digest" "$expected" >&2
    exit 1
  fi
  image=${ref%:*}
  if gh attestation verify "oci://$image@$digest" --repo "$GITHUB_REPOSITORY" \
    --cert-identity "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/.github/workflows/$signer@refs/heads/main" \
    --cert-oidc-issuer https://token.actions.githubusercontent.com \
    --source-ref refs/heads/main --source-digest "$GITHUB_SHA" --deny-self-hosted-runners >&2; then
    printf 'digest=%s\nsigned=true\n' "$digest"
  elif [ "$allow_unsigned" = --allow-unsigned ] && [ "$digest" = "$expected" ]; then
    # An interrupted job put our already built bytes at the tag but did not sign them.
    printf 'digest=%s\nsigned=false\n' "$digest"
  else
    printf '%s has neither the expected digest nor the current release attestation.\n' "$ref" >&2
    exit 1
  fi
elif [ "$(tail -n 1 "$errors")" != "ERROR: $ref: not found" ]; then
  # Keep both markers and the diagnostic on one stream; the runner reads stdout and stderr independently.
  stop_token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n') || exit 1
  [[ $stop_token =~ ^[0-9a-f]{32}$ ]] || exit 1
  printf '::stop-commands::%s\n' "$stop_token" >&2 || exit 1
  cat -- "$errors" >&2 || :
  printf '\n::%s::\n' "$stop_token" >&2 || :
  exit 1
fi
