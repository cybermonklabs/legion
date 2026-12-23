#!/usr/bin/env bash
set -euo pipefail

if (($# != 3)); then
  echo "usage: .github/scripts/dispatch-e2e-prepare.sh <selection.json> <job> <leg>" >&2
  exit 2
fi
manifest=$1 job=$2 leg=$3
fail() {
  echo "::error::dispatch-e2e-prepare: $job leg $leg: $*" >&2
  exit 1
}
[[ -f "$manifest" ]] || fail "the selection manifest $manifest does not exist"
entry=$(jq -c --arg job "$job" --arg leg "$leg" '.legs[$job][$leg] // null' "$manifest") ||
  fail "$manifest is not a selection manifest"
[[ $entry != null ]] || fail "$manifest holds no entry for $job leg $leg"
facts=$(jq -r '[.playwright, .dispatch_host, .docs_chromium] | if all(type == "boolean") then map(tostring) | join(" ") else empty end' <<<"$entry")
[[ -n $facts ]] ||
  fail "the entry for $job leg $leg holds no boolean playwright, dispatch_host and docs_chromium: $entry"
read -r playwright dispatch_host docs_chromium <<<"$facts"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
readonly root
readonly pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6

if [[ $playwright != true && $dispatch_host != true && $docs_chromium != true ]]; then
  echo "dispatch-e2e-prepare: $job leg $leg holds no Playwright target, so the leg needs none of this"
  exit 0
fi
echo "dispatch-e2e-prepare: $job leg $leg: playwright=$playwright dispatch_host=$dispatch_host docs_chromium=$docs_chromium"

cd "$root"
if [[ -d node_modules ]]; then
  echo "dispatch-e2e-prepare: the leg's node_modules is in place, so the script installs nothing"
else
  bun install --frozen-lockfile --ignore-scripts
fi
if [[ $playwright == true || $dispatch_host == true ]]; then
  bun packages/contracts/scripts/gen-api.ts
  (cd packages/contracts && bun run build:dispatch)
fi

if [[ $dispatch_host == true ]]; then
  (cd packages/dispatch && bunx playwright install chromium)
  docker pull ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
  export DISPATCH_E2E_PG_IMAGE=$pg_image
  echo "dispatch-e2e-prepare: DISPATCH_E2E_PG_IMAGE=$DISPATCH_E2E_PG_IMAGE"
  if [[ -n "${GITHUB_ENV:-}" ]]; then
    printf 'DISPATCH_E2E_PG_IMAGE=%s\n' "$DISPATCH_E2E_PG_IMAGE" >>"$GITHUB_ENV"
  fi
fi

if [[ $docs_chromium == true ]]; then
  (cd docs/site && bunx playwright install chromium)
fi
echo "dispatch-e2e-prepare: done"
