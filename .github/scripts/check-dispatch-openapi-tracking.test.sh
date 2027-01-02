#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git -C "$work" init -q
printf '%s\n' '/packages/contracts/generated/' > "$work/.gitignore"
git -C "$work" add .gitignore

run_guard() {
  status=0
  output=$(cd "$work" && bash "$script_dir/check-dispatch-openapi-tracking.sh" 2>&1) || status=$?
}

for path in \
  packages/contracts/schemas/dispatch-openapi/paths/restored.json \
  packages/contracts/schemas/dispatch-openapi-v2/components/restored.json \
  packages/contracts/schemas/dispatch-openapi-internal/paths/restored.json \
  packages/contracts/schemas/dispatch-openapi-test-hooks/paths/restored.json \
  packages/contracts/schemas/dispatch-openapi.json \
  packages/contracts/schemas/dispatch-openapi-v2.json \
  packages/contracts/schemas/dispatch-openapi-internal.json \
  packages/contracts/schemas/dispatch-openapi-test-hooks.json \
  packages/contracts/generated/dispatch-api-v1/openapi.json \
  packages/contracts/generated/dispatch-api-v2/openapi.json \
  packages/contracts/generated/dispatch-api-internal/openapi.json \
  packages/contracts/generated/dispatch-api-test-hooks/openapi.json \
  packages/contracts/src/dispatch-api.generated.ts \
  packages/contracts/src/dispatch-api-v2.generated.ts \
  packages/contracts/src/dispatch-api-internal.generated.ts \
  packages/contracts/src/dispatch-api-test-hooks.generated.ts; do
  mkdir -p "$work/$(dirname "$path")"
  printf '{}\n' > "$work/$path"
  git -C "$work" add -f -- "$path"
  run_guard
  check "rejects tracked $path" "$(is "$status" 1)"
  check '  names the path' "$(contains "$output" "$path")"
  git -C "$work" rm --cached -q -- "$path"
done

sibling=packages/contracts/fixtures/dispatch-openapi-v2-cli-members.json
mkdir -p "$work/$(dirname "$sibling")"
printf '{}\n' > "$work/$sibling"
git -C "$work" add -- "$sibling"
run_guard
check 'allows the independent CLI fixture and untracked build outputs' "$(is "$status" 0)"
summary 'Dispatch OpenAPI tracking guard'
