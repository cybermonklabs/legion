#!/usr/bin/env bash
set -euo pipefail

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN="$PGBIN" TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
output=$TEST_UNDECLARED_OUTPUTS_DIR/test-results
printf 'startup phase %s sealed browser launcher entered\n' "$EPOCHREALTIME" >&2
if [[ -n ${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:-} ]]; then
  export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/$BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE"
fi

case ${1:-} in
  embedder)
    exec e2e/name-files.sh bun run e2e:embedder:run -- --output "$output"
    ;;
  chromium-alone|chromium-bus|firefox-alone|iphone-alone|webkit-alone)
    projects=()
    for project in "$@"; do
      case $project in
        chromium-alone|chromium-bus|firefox-alone|iphone-alone|webkit-alone)
          projects+=("--project=$project")
          ;;
        *)
          echo "e2e/sealed-browser-run.sh: $project is neither a lone nor a bus project" >&2
          exit 2
          ;;
      esac
    done
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    export PLAYWRIGHT_BLOB_OUTPUT_DIR="$TEST_UNDECLARED_OUTPUTS_DIR/blob-report"
    export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$1.zip"
    rows=$TEST_UNDECLARED_OUTPUTS_DIR/rows
    worker_logs=$TEST_UNDECLARED_OUTPUTS_DIR/dispatch-e2e-record/workers/worker-0
    mkdir -p "$rows" "$worker_logs"
    real_scratch=$(mktemp -d "${TEST_TMPDIR:?Bazel must supply a private test directory}/dispatch-sealed.XXXXXXXX")
    scratch=${TMPDIR:?the Bun runner must supply a short private temporary directory}/s
    keep_scratch=false
    trap 'rm -f -- "$scratch" || :; if [[ $keep_scratch == false ]]; then rm -rf -- "${real_scratch:?}" || :; fi' EXIT
    ln -s -- "$real_scratch" "$scratch"
    export TMPDIR="$scratch" DISPATCH_E2E_KEEP_LOGS=1
    log=$worker_logs/dispatch.log
    status=0
    e2e/name-files.sh bunx playwright test --config e2e/playwright.config.ts \
      "${projects[@]}" --workers=1 --output "$output" |& tee "$log" || status=$?
    sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$log" | tail -n 1 > "$rows/alone-$1.txt"
    for postgres_log in "$real_scratch"/dispatch-e2e-run-*/worker-0/postgres.log; do
      [[ -f "$postgres_log" ]] || continue
      if ! cp -- "$postgres_log" "$worker_logs/"; then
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
    echo 'usage: e2e/sealed-browser-run.sh <embedder | chromium-alone|chromium-bus|firefox-alone|iphone-alone|webkit-alone ...>' >&2
    exit 2
    ;;
esac
