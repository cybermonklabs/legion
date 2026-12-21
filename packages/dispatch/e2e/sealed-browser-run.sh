#!/usr/bin/env bash
# Run a single Dispatch browser profile after dispatch-browser-built-inputs.sh exports the app.
# Bazel retains the Playwright report and traces under TEST_UNDECLARED_OUTPUTS_DIR.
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
    export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
    exec e2e/name-files.sh bunx playwright test --config e2e/playwright.config.ts \
      --project="$1" --workers=1 --output "$output"
    ;;
  *)
    echo 'usage: e2e/sealed-browser-run.sh <embedder|chromium-alone|chromium-bus|firefox-alone|webkit-alone>' >&2
    exit 2
    ;;
esac
