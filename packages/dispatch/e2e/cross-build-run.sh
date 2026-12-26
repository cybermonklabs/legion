#!/usr/bin/env bash
set -euo pipefail

: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PREVIOUS_LEDGER="$TEST_UNDECLARED_OUTPUTS_DIR/previous-build-ledger"
mkdir -p "$DISPATCH_E2E_PREVIOUS_LEDGER"
record() {
  local uptime
  read -r uptime _ < /proc/uptime
  printf '{"schema":1,"event":"%s","pid":%s,"clock":{"domain":"linux-proc-uptime","monotonicSeconds":"%s"}}\n' \
    "$1" "$$" "$uptime" >> "$DISPATCH_E2E_PREVIOUS_LEDGER/wrapper.jsonl"
  sync -d "$DISPATCH_E2E_PREVIOUS_LEDGER/wrapper.jsonl"
}
record wrapper.begin
trap 'record wrapper.end' EXIT

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
dir="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
commit=$(<"$dir/COMMIT")
if [[ "$commit" != "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?the target must name its earlier commit}" ]]; then
  echo "cross-build-run: Dispatch B is $commit, expected $DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE" >&2
  exit 1
fi
record wrapper.commit-accepted
export DISPATCH_PREVIOUS_BUILD="$dir"
export DISPATCH_E2E_PG_BIN="$PGBIN"
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
case "${1:-run}" in
  discover)
    export DISPATCH_E2E_PREVIOUS_DISCOVERY=1
    diagnostic_args=(--list)
    ;;
  run) diagnostic_args=(--grep '^.*safe delete: flag and capability: returning tab:.*$') ;;
  *)
    record wrapper.invalid-mode
    echo 'usage: cross-build-run.sh [discover|run]' >&2
    exit 2
    ;;
esac
record wrapper.playwright.begin
if bun run e2e:multiprocess:run -- \
  --project=chromium --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" \
  --add-reporter "$PWD/e2e/previous-build-diagnostic-reporter.ts" \
  "${diagnostic_args[@]}" e2e/cross-build.multiprocess.e2e.ts; then
  record wrapper.playwright.end
else
  status=$?
  record wrapper.playwright.failed
  exit "$status"
fi
