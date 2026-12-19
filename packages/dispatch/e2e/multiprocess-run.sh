#!/usr/bin/env bash
# //packages/dispatch:e2e_multiprocess: two Playwright runs against the harness's Postgres in
# Docker. First the dashboard against two server processes, both serving this tree's dashboard;
# then a sign-in across them, which names its one spec: the same OIDC profile also selects the
# verified GitHub specs, which //packages/dispatch:e2e_verified_github runs with the webhook
# listener and the signed-IAP server they need.
#
#   e2e/multiprocess-run.sh
#
# The stall row of the dashboard run reads DISPATCH_E2E_PG_STALL_DIR. Where RUNNER_TEMP reaches the
# target (dispatch-browser.yaml's multiprocess job passes it with --test_env), that job's steps
# made the stall directory and pass it as DISPATCH_E2E_PG_STALL_DIR. Otherwise the target makes
# one of its own under its $TEST_TMPDIR.
#
# Each run writes its Playwright output under e2e/test-results/e2e_multiprocess/<run> (--output,
# which Playwright resolves from this package): a run empties its output directory when it starts.
#
# Run from packages/dispatch, as the target runs it (bazel/sh/checkout.sh --in packages/dispatch).
# DISPATCH_E2E_WEB_DIST names the dashboard, or a local run uses web/dist.
set -euo pipefail

output=e2e/test-results/e2e_multiprocess
if [[ -z "${RUNNER_TEMP:-}" ]]; then
  : "${TEST_TMPDIR:?e2e/multiprocess-run.sh makes its stall directory under TEST_TMPDIR, which Bazel sets}"
  export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
fi

bun run e2e:multiprocess:run -- --output "$output/two-processes"
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc \
  NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
  bunx playwright test --config e2e/playwright.config.ts --output "$output/sign-in" \
  e2e/signin.multiprocess.e2e.ts
