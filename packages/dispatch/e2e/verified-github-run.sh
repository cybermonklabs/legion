#!/usr/bin/env bash
# //packages/dispatch:e2e_verified_github: the verified GitHub rows in the two-process OIDC profile.
# The UI and account rows run beside the cache rows and the Verification tab's rows of a check CI
# proves. Each set has its own stack and one worker. Only the cache stack needs JetStream, the
# Postgres notification relay and the real webhook listener with the CI copies on
# (DISPATCH_E2E_GITHUB_EVENTS=1). List both sets of rows first; neither retries a row.
#
# Each stack's Postgres starts from the PostgreSQL 18 tree the target declares: its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). The traces and reports of
# each run have their own directories, so neither Playwright process can overwrite the other's.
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
TEST_UNDECLARED_OUTPUTS_DIR= run --list "${ui[@]}"
DISPATCH_E2E_GITHUB_EVENTS=1 TEST_UNDECLARED_OUTPUTS_DIR= run --list "${cache[@]}"

ui_report=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/ui}
cache_report=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/cache}
if [[ -n $ui_report ]]; then
  mkdir -p "$ui_report" "$cache_report"
fi

# Keep each run's list reporter readable instead of interleaving the two processes' output.
# Print the buffered output on every exit, including a Bazel timeout's termination signal.
log=$(mktemp)
trap 'cat -- "$log"; rm -f -- "$log"' EXIT
TEST_UNDECLARED_OUTPUTS_DIR=$ui_report run --output "$output/ui" "${ui[@]}" >"$log" 2>&1 &
ui_pid=$!
cache_rc=0
DISPATCH_E2E_GITHUB_EVENTS=1 TEST_UNDECLARED_OUTPUTS_DIR=$cache_report run \
  --output "$output/cache" "${cache[@]}" || cache_rc=$?
ui_rc=0
wait "$ui_pid" || ui_rc=$?

# The Bazel report reader expects this name at the root. Keep both reports in their own
# directories. Publish the UI report if that run fails; otherwise publish the cache report.
if [[ -n $ui_report ]]; then
  report=$cache_report/playwright-report.json
  if ((ui_rc != 0)); then report=$ui_report/playwright-report.json; fi
  if [[ -f $report ]]; then cp "$report" "$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json"; fi
fi
if ((ui_rc != 0)); then exit "$ui_rc"; fi
exit "$cache_rc"
