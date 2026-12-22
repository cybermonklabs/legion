#!/usr/bin/env bash
# Run one measured Playwright shard and retain the browser lane's row and blob reports.
set -euo pipefail

[[ ${1:-} =~ ^--shard=([1-9][0-9]*)/[1-9][0-9]*$ ]] || {
  printf 'Usage: %s --shard=N/M --project=chromium-layout <spec>...\n' "$0" >&2
  exit 2
}
leg=layout-shard-${BASH_REMATCH[1]}
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel did not set the test outputs directory}
export DISPATCH_E2E_PG_BIN=${PGBIN:?Bazel did not supply PostgreSQL}
export DISPATCH_E2E_KEEP_LOGS=1
# PostgreSQL puts Unix sockets under TMPDIR. Bazel's output path can be longer than a socket name.
scratch=$(mktemp -d /tmp/dispatch-layout.XXXXXXXX)
trap 'rm -rf -- "${scratch:?}"' EXIT
export TMPDIR=$scratch
export DISPATCH_E2E_LEG_NAME=$leg
export DISPATCH_E2E_LEG_ROWS_DIR="$out/rows"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
worker_logs="$out/dispatch-e2e-record/workers"
mkdir -p "$worker_logs" "$DISPATCH_E2E_LEG_ROWS_DIR"
start=$SECONDS
status=0
bunx playwright test --config=e2e/playwright.config.ts --workers=4 \
  --reporter=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts \
  --output="$out/test-results" "$@" || status=$?
printf '%s\n' "$((SECONDS - start))" > "$DISPATCH_E2E_LEG_ROWS_DIR/$leg.seconds"
for log in "$scratch"/dispatch-e2e-run-*/worker-*/log; do
  [[ -d "$log" ]] || continue
  worker=${log%/log}
  mkdir -p "$worker_logs/${worker##*/}/log"
  cp -a -- "$log/." "$worker/postgres.log" "$worker_logs/${worker##*/}/log/"
done
if ((status != 0)); then exit "$status"; fi
ran="$DISPATCH_E2E_LEG_ROWS_DIR/$leg.ran.jsonl"
test -s "$ran"
wc -l < "$ran" > "$DISPATCH_E2E_LEG_ROWS_DIR/$leg.txt"
