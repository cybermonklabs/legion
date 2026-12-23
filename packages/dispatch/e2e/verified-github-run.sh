#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?e2e/verified-github-run.sh starts each stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_verified_github}

run() {
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 "$@"
}

ui=(e2e/github-line-snippets.e2e.ts e2e/github-account-link.multiprocess.e2e.ts)
cache=(e2e/github-snippet-cache.multiprocess.e2e.ts)

export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
TEST_UNDECLARED_OUTPUTS_DIR= run --list "${ui[@]}"
DISPATCH_E2E_GITHUB_EVENTS=1 TEST_UNDECLARED_OUTPUTS_DIR= run --list "${cache[@]}"

ui_report=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/ui}
cache_report=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/cache}
if [[ -n $ui_report ]]; then
  mkdir -p "$ui_report" "$cache_report"
fi

log=$(mktemp)
trap 'cat -- "$log"; rm -f -- "$log"' EXIT
TEST_UNDECLARED_OUTPUTS_DIR=$ui_report run --output "$output/ui" "${ui[@]}" >"$log" 2>&1 &
ui_pid=$!
cache_rc=0
DISPATCH_E2E_GITHUB_EVENTS=1 TEST_UNDECLARED_OUTPUTS_DIR=$cache_report run \
  --output "$output/cache" "${cache[@]}" || cache_rc=$?
ui_rc=0
wait "$ui_pid" || ui_rc=$?

if [[ -n $ui_report ]]; then
  report=$cache_report/playwright-report.json
  if ((ui_rc != 0)); then report=$ui_report/playwright-report.json; fi
  if [[ -f $report ]]; then cp "$report" "$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json"; fi
fi
if ((ui_rc != 0)); then exit "$ui_rc"; fi
exit "$cache_rc"
