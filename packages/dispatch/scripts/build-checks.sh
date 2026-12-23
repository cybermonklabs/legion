#!/usr/bin/env bash
set -euo pipefail

bun run build:web -- --manifest
ls -l web/dist/THIRD_PARTY_NOTICES.txt
bun web/scripts/today-chunks.ts dist
if ! compgen -G 'web/dist/assets/*.js' >/dev/null; then
  echo "build-checks: web/dist/assets holds no .js chunk to read for the test hook" >&2
  exit 1
fi
if grep -l -- __dispatchQueryActivity web/dist/assets/*.js; then
  echo "build-checks: the chunks above carry the test build's __dispatchQueryActivity" >&2
  exit 1
fi
bun run check:bundle-budget
bun run check:classes
bun run check:asset-sizes
