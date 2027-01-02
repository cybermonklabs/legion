#!/usr/bin/env bash
set -euo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile
mkdir -p /work/shots
cd packages/dispatch
DISPATCH_E2E_PG_BIN="$(pg_config --bindir)"
export DISPATCH_E2E_PG_BIN
unset DATABASE_URL
bun run build:contracts
bun run build:web:test
T3_SHOTS=/work/shots bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list e2e/t3-access.e2e.ts
