#!/usr/bin/env bash
set -euo pipefail

image=${1:?image repository}
shift
[ "$#" -eq 2 ]
archives=("$@")
ref="$image:$GITHUB_SHA"
script_dir=$(dirname -- "${BASH_SOURCE[0]}")
existing=$("$script_dir/release-registry-image.sh" "$ref" release-envoy-listener.yaml)
if [ -n "$existing" ]; then
  printf '%s\n' "$existing"
  exit 0
fi
sources=()
for source in "$@"; do
  digest=$(tar -xOf "$source" index.json | jq -er '.manifests | select(length == 1) | .[0].digest | select(test("^sha256:[0-9a-f]{64}$"))')
  sources+=("$image@$digest")
done
annotation="index:org.opencontainers.image.revision=$GITHUB_SHA"
for i in "${!sources[@]}"; do
  skopeo copy --all --preserve-digests "oci-archive:${archives[i]}" "docker://${sources[i]}" >&2
done
manifest=$(docker buildx imagetools create --dry-run --annotation "$annotation" "${sources[@]}")
sum=$(printf '%s' "$manifest" | sha256sum)
digest="sha256:${sum%% *}"
docker buildx imagetools create --tag "$image@$digest" --annotation "$annotation" "${sources[@]}" >&2
stored=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$image@$digest")
if [ "$stored" != "$digest" ]; then
  printf '%s holds digest %s; expected %s.\n' "$image@$digest" "$stored" "$digest" >&2
  exit 1
fi
printf 'digest=%s\nsigned=false\n' "$digest"
