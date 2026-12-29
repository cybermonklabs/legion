#!/usr/bin/env bash
set -euo pipefail

if [[ -z "${DISPATCH_E2E_PG_BIN:-}" ]]; then
  export DISPATCH_E2E_PG_BIN="${PGBIN:?the target must declare PostgreSQL}"
fi
export DISPATCH_E2E_CHROMIUM_NETLINK="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK:?}"
previous="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the previous release}"
[[ -d "$previous/web" && -f "$previous/COMMIT" ]] || exit 2
[[ "$(<"$previous/COMMIT")" == "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?}" ]] || exit 2
export DISPATCH_E2E_WEB_DIST_B="$previous/web"
source e2e/tools/dispatch-release-chromium.sh
export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_SUPERVISED_STACK=web
export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
exec bun e2e/cross-build-driver.ts --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 \
  --output "${TEST_UNDECLARED_OUTPUTS_DIR:?}/test-results" \
  e2e/edit-size-previous.multiprocess.e2e.ts
