#!/usr/bin/env bash
set -euo pipefail

image=${1:?image repository}
shift
[ "$#" -eq 2 ]
archives=("$@")
ref="$image:$GITHUB_SHA"
script_dir=$(dirname -- "${BASH_SOURCE[0]}")
if existing=$("$script_dir/release-registry-image.sh" "$ref" release-envoy-listener.yaml); then
  if [ -n "$existing" ]; then printf '%s\n' "$existing"; exit 0; fi
  missing=true
else
  missing=false
fi
sources=()
for source in "$@"; do
  digest=$(tar -xOf "$source" index.json | jq -er '.manifests | select(length == 1) | .[0].digest | select(test("^sha256:[0-9a-f]{64}$"))')
  sources+=("$image@$digest")
done
annotation="index:org.opencontainers.image.revision=$GITHUB_SHA"
if ! $missing; then
  # Derive the same manifest with Buildx but make no writes to an existing tag.
  manifest=$(docker buildx imagetools create --dry-run --annotation "$annotation" "${sources[@]}")
  expected=$(printf '%s' "$manifest" | sha256sum)
  existing=$("$script_dir/release-registry-image.sh" "$ref" release-envoy-listener.yaml "sha256:${expected%% *}")
  [ -n "$existing" ]
  printf '%s\n' "$existing"
  exit 0
fi
for i in "${!sources[@]}"; do
  skopeo copy --all --preserve-digests "oci-archive:${archives[i]}" "docker://${sources[i]}" >&2
done
docker buildx imagetools create --tag "$ref" --annotation "$annotation" "${sources[@]}" >&2
digest=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$ref")
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]
printf 'digest=%s\nsigned=false\n' "$digest"
