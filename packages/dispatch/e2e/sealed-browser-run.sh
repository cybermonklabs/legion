#!/usr/bin/env bash
# Run a single Dispatch browser profile after dispatch-browser-built-inputs.sh exports the app.
# Bazel retains the Playwright reports, traces and worker logs under TEST_UNDECLARED_OUTPUTS_DIR.
set -euo pipefail

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
output=$TEST_UNDECLARED_OUTPUTS_DIR/test-results

case ${1:-} in
  embedder)
    exec e2e/name-files.sh bun run e2e:embedder:run -- --output "$output"
    ;;
  chromium-alone|chromium-bus|firefox-alone|webkit-alone)
    # The alone projects measure a single worker and keep their normal Playwright reporters.
    # The browser row reader (e2e/tools/dispatch-browser-target-rows.ts) also reads each alone
    # target's blob report and row count from its outputs: the config adds the blob reporter when
    # PLAYWRIGHT_BLOB_OUTPUT_NAME is set, and the count is the list reporter's `Running N tests` line.
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    export PLAYWRIGHT_BLOB_OUTPUT_DIR="$TEST_UNDECLARED_OUTPUTS_DIR/blob-report"
    export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$1.zip"
    rows=$TEST_UNDECLARED_OUTPUTS_DIR/rows
    worker_logs=$TEST_UNDECLARED_OUTPUTS_DIR/dispatch-e2e-record/workers/worker-0
    mkdir -p "$rows" "$worker_logs"
    # Keep the socket path short. PostgreSQL writes its own log under the run directory in TMPDIR.
    scratch=$(mktemp -d /tmp/dispatch-sealed.XXXXXXXX)
    keep_scratch=false
    trap 'if [[ $keep_scratch == false ]]; then rm -rf -- "${scratch:?}" || :; fi' EXIT
    export TMPDIR="$scratch" DISPATCH_E2E_KEEP_LOGS=1
    # Dispatch and the fakes log to stderr for one worker. This file also contains Playwright output.
    log=$worker_logs/dispatch.log
    status=0
    e2e/name-files.sh bunx playwright test --config e2e/playwright.config.ts \
      --project="$1" --workers=1 --output "$output" |& tee "$log" || status=$?
    sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$log" | tail -n 1 > "$rows/alone-$1.txt"
    for postgres_log in "$scratch"/dispatch-e2e-run-*/worker-0/postgres.log; do
      [[ -f "$postgres_log" ]] || continue
      if ! cp -- "$postgres_log" "$worker_logs/postgres.log"; then
        keep_scratch=true
        printf '::error::Cannot copy %s to %s; keeping the source.\n' \
          "$postgres_log" "$worker_logs/postgres.log" >&2
        if (( status == 0 )); then
          status=1
        fi
      fi
    done
    exit "$status"
    ;;
  *)
    echo 'usage: e2e/sealed-browser-run.sh <embedder|chromium-alone|chromium-bus|firefox-alone|webkit-alone>' >&2
    exit 2
    ;;
esac
