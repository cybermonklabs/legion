#!/usr/bin/env bash
# Check the native processor image without any service configuration.
set -euo pipefail
image=${1:?usage: check-intake-processor-image.sh IMAGE}
scratch=$(mktemp -d) || exit 1
container=
inventory_rejected=0
cleanup() {
  local status=$?
  if [ "$status" -eq 65 ] && [ "$inventory_rejected" -eq 0 ]; then status=1; fi
  if [ -n "$container" ]; then docker rm -f "$container" >/dev/null || status=1; fi
  rm -rf "$scratch" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
container=$(docker create "$image")
docker export "$container" | tar -t > "$scratch/files"
cat "$scratch/files"
entrypoint=$(docker image inspect --format '{{json .Config.Entrypoint}}' "$image")
printf 'entrypoint: %s\n' "$entrypoint"
test "$entrypoint" = '["/usr/local/bin/envoy-intake-processor"]'
binaries=()
while IFS= read -r file; do
  if [[ $file =~ (^|/)((envoy-|agent-secrets)[^/]*|cipher|dispatch)$ || $file =~ ^usr/local/bin/. ]]; then
    binaries+=("$file")
  fi
done < "$scratch/files"
if [ "${#binaries[@]}" -ne 1 ] || [ "${binaries[0]}" != usr/local/bin/envoy-intake-processor ]; then
  echo 'processor-image-check: unexpected Envoy binaries' >&2
  # Only this policy rejection uses 65. Cleanup failures replace it with a tool failure.
  inventory_rejected=1
  exit 65
fi
docker run --rm "$image" --help > "$scratch/usage"
cat "$scratch/usage"
test "$(head -n 1 "$scratch/usage")" = 'usage: envoy-intake-processor'
