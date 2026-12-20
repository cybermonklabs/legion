#!/usr/bin/env bash
# //packages/dispatch:e2e_verified_github: the verified GitHub rows in the two-process OIDC profile.
# UI and ACCOUNT run in one Playwright run, then CACHE and the Verification tab's rows of a check CI
# proves in a second with DISPATCH_E2E_GITHUB_EVENTS=1, which gives both servers the stack's
# JetStream, the Postgres notification relay and the real webhook listener with the CI copies on.
# Each run lists its rows with --list first, so a row a selection drops is seen rather than missing;
# each runs Chromium with one worker and retries no row.
#
# Each stack's Postgres starts from the PostgreSQL 18 tree the target declares: its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). Each run writes its traces under
# a directory of its own beneath the target's undeclared outputs, so the second run empties nothing
# of the first's.
#
# Each run's Chromium preloads e2e/chromium-netlink.c, as every Chromium of the browser suite does
# (e2e/chromium-network.ts). The target's sandbox has a loopback alone, where Chromium would read
# navigator.onLine as false, which changes how a page recovers from a failed script download
# (web/src/features/shell/DeploymentResilience.tsx); refused its NETLINK_ROUTE socket, it reads
# navigator.onLine as true.
#
# Run from packages/dispatch, as the target runs it (bazel/bun/runner.sh, directory
# packages/dispatch), after .github/scripts/dispatch-browser-built-inputs.sh has exported the built
# programs.
set -euo pipefail

: "${PGBIN:?e2e/verified-github-run.sh starts each stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_verified_github}

run() {
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 "$@"
}

ui=(e2e/github-line-snippets.e2e.ts e2e/github-account-link.multiprocess.e2e.ts)
cache=(e2e/github-snippet-cache.multiprocess.e2e.ts e2e/verification-ci.multiprocess.e2e.ts)

export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
run --list "${ui[@]}"
run --output "$output/ui" "${ui[@]}"
DISPATCH_E2E_GITHUB_EVENTS=1 run --list "${cache[@]}"
DISPATCH_E2E_GITHUB_EVENTS=1 run --output "$output/cache" "${cache[@]}"
