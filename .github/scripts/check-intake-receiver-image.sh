#!/usr/bin/env bash
# Check the native receiver image without any service configuration.
set -euo pipefail
image=${1:?usage: check-intake-receiver-image.sh IMAGE}
scratch=$(mktemp -d)
container=
cleanup() {
  if [ -n "$container" ]; then docker rm -f "$container" >/dev/null; fi
  rm -rf "$scratch"
}
trap cleanup EXIT
container=$(docker create "$image")
docker export --output "$scratch/rootfs.tar" "$container"
tar -tf "$scratch/rootfs.tar" > "$scratch/files"
cat "$scratch/files"
entrypoint=$(docker image inspect --format '{{json .Config.Entrypoint}}' "$image")
printf 'entrypoint: %s\n' "$entrypoint"
test "$entrypoint" = '["/usr/local/bin/envoy-intake-receiver"]'
mapfile -t binaries < <(grep -E '(^|/)(envoy-[^/]+|agent-secrets|cipher|dispatch)$' "$scratch/files")
test "${#binaries[@]}" -eq 1
test "${binaries[0]}" = usr/local/bin/envoy-intake-receiver
docker run --rm "$image" --help
