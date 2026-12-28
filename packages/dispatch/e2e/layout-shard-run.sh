#!/usr/bin/env bash
set -euo pipefail

[[ ${1:-} =~ ^--shard=([1-9][0-9]*)/[1-9][0-9]*$ ]] || {
  printf 'Usage: %s --shard=N/M --project=chromium-layout <spec>...\n' "$0" >&2
  exit 2
}
leg=layout-shard-${BASH_REMATCH[1]}
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel did not set the test outputs directory}
export DISPATCH_E2E_PG_BIN=${PGBIN:?Bazel did not supply PostgreSQL}
export DISPATCH_E2E_KEEP_LOGS=1
real_scratch=$(mktemp -d "${TEST_TMPDIR:?Bazel did not set the test temporary directory}/dispatch-layout.XXXXXXXX")
scratch=${TMPDIR:?the Bun runner did not supply a short private temporary directory}/s
trap 'rm -f -- "$scratch" || :; rm -rf -- "${real_scratch:?}"' EXIT
ln -s -- "$real_scratch" "$scratch"
export TMPDIR=$scratch
# The runner compiles Playwright's bundles before it starts the 5 workers, which load the same
# bundles. With a compile cache the workers read that compiled code rather than compile it again
# (hosted run 52322579827: worker start 0.2 s shorter); e2e/global-setup.ts writes it in time.
export NODE_COMPILE_CACHE="$real_scratch/node-compile-cache"
export DISPATCH_E2E_LEG_NAME=$leg
export DISPATCH_E2E_LAYOUT_SHARD=1
export DISPATCH_E2E_PG_TEMPLATE="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:?}"
export DISPATCH_E2E_LEG_ROWS_DIR="$out/rows"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
worker_logs="$out/dispatch-e2e-record/workers"
mkdir -p "$worker_logs" "$DISPATCH_E2E_LEG_ROWS_DIR"
reporters=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts
junit_env=()
if [[ -n ${XML_OUTPUT_FILE:-} ]]; then
  reporters+=,junit
  junit_env=(PLAYWRIGHT_JUNIT_OUTPUT_FILE="$XML_OUTPUT_FILE" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1)
fi
start=$SECONDS
status=0
env "${junit_env[@]}" node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --workers=5 \
  --reporter="$reporters" --output="$out/test-results" "$@" || status=$?
printf '%s\n' "$((SECONDS - start))" > "$DISPATCH_E2E_LEG_ROWS_DIR/$leg.seconds"
for log in "$scratch"/dispatch-e2e-run-*/worker-*/log; do
  [[ -d "$log" ]] || continue
  worker=${log%/log}
  mkdir -p "$worker_logs/${worker##*/}"
  cp -a -- "$log/." "$worker/postgres.log" "$worker_logs/${worker##*/}/"
done
if ((status != 0)); then exit "$status"; fi
ran="$DISPATCH_E2E_LEG_ROWS_DIR/$leg.ran.jsonl"
test -s "$ran"
wc -l < "$ran" > "$DISPATCH_E2E_LEG_ROWS_DIR/$leg.txt"
