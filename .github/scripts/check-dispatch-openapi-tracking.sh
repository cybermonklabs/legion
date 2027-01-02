#!/usr/bin/env bash
set -euo pipefail

root=$(git rev-parse --show-toplevel)
tracked=$(git -C "$root" ls-files --cached -- \
  packages/contracts/schemas/dispatch-openapi \
  packages/contracts/schemas/dispatch-openapi-v2 \
  packages/contracts/schemas/dispatch-openapi-internal \
  packages/contracts/schemas/dispatch-openapi-test-hooks \
  packages/contracts/schemas/dispatch-openapi.json \
  packages/contracts/schemas/dispatch-openapi-v2.json \
  packages/contracts/schemas/dispatch-openapi-internal.json \
  packages/contracts/schemas/dispatch-openapi-test-hooks.json \
  packages/contracts/generated \
  packages/contracts/src/dispatch-api.generated.ts \
  packages/contracts/src/dispatch-api-v2.generated.ts \
  packages/contracts/src/dispatch-api-internal.generated.ts \
  packages/contracts/src/dispatch-api-test-hooks.generated.ts) || {
  printf '%s\n' 'Dispatch OpenAPI tracking: could not read the Git index.' >&2
  exit 1
}
if [[ -n $tracked ]]; then
  printf '%s\n%s\n' 'Dispatch OpenAPI documents and types are build outputs. Remove these paths from Git:' "$tracked" >&2
  exit 1
fi
