#!/usr/bin/env bash
# //packages/dispatch:e2e_verified_github: the verified GitHub rows in the two-process OIDC profile.
# The UI/account and cache profiles run in independent one-worker shards. Only the cache
# profile starts JetStream and the Postgres notification relay (DISPATCH_E2E_GITHUB_EVENTS=1).
# Neither profile retries a row.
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
# packages/dispatch), after packages/dispatch/e2e/tools/dispatch-browser-built-inputs.sh has exported the built
# programs.
set -euo pipefail

: "${PGBIN:?e2e/verified-github-run.sh starts each stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_verified_github}

playwright=(bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1)

ui=(e2e/github-line-snippets.e2e.ts e2e/github-account-link.multiprocess.e2e.ts)
cache=(e2e/github-snippet-cache.multiprocess.e2e.ts)

export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc
pids=()
names=()
logs=$(mktemp -d)
blobs=$logs/blobs
mkdir -p "$blobs"
cleanup() {
  if ((${#pids[@]})); then
    kill "${pids[@]}" 2>/dev/null || true
    wait "${pids[@]}" 2>/dev/null || true
  fi
  rm -rf -- "$logs"
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

count_cases() {
  local events=$1
  shift
  DISPATCH_E2E_GITHUB_EVENTS=$events TEST_UNDECLARED_OUTPUTS_DIR='' XML_OUTPUT_FILE='' \
    "${playwright[@]}" --list "$@" | sed -n 's/^Total: \([0-9][0-9]*\) tests\{0,1\} in .*/\1/p'
}

count_cases "" "${ui[@]}" >"$logs/ui-count" &
ui_lister=$!
count_cases 1 "${cache[@]}" >"$logs/cache-count" &
cache_lister=$!
wait "$ui_lister"
wait "$cache_lister"
ui_cases=$(<"$logs/ui-count")
cache_cases=$(<"$logs/cache-count")
if ! ((${ui_cases:-0} > 0 && ${cache_cases:-0} > 0)); then
  printf '::error::a verified GitHub profile selected no case: UI %s, cache %s\n' "${ui_cases:-0}" "${cache_cases:-0}" >&2
  exit 1
fi
printf 'verified GitHub cases: UI %s, cache %s\n' "$ui_cases" "$cache_cases"

start_shards() {
  local lane=$1 events=$2 count=$3 shard name report
  shift 3
  for ((shard = 1; shard <= count; shard++)); do
    name=$lane-$shard
    report=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/$name}
    if [[ -n $report ]]; then mkdir -p "$report"; fi
    DISPATCH_E2E_GITHUB_EVENTS=$events TEST_UNDECLARED_OUTPUTS_DIR=$report XML_OUTPUT_FILE='' \
      PLAYWRIGHT_BLOB_OUTPUT_DIR=$logs/$name-blob PLAYWRIGHT_BLOB_OUTPUT_NAME=${report:+"$name.zip"} \
      exec "${playwright[@]}" --shard="$shard/$count" --output "$output/$name" "$@" >"$logs/$name" 2>&1 &
    pids+=("$!")
    names+=("$name")
  done
}

start_shards ui "" 5 "${ui[@]}"
start_shards cache 1 3 "${cache[@]}"

status=0
for i in "${!pids[@]}"; do
  rc=0
  wait "${pids[i]}" || rc=$?
  unset 'pids[i]'
  cat -- "$logs/${names[i]}"
  if ((rc != 0 && status == 0)); then
    status=$rc
  fi
done

# The test-log collector expects the complete report at the root of the undeclared outputs.
# Keep each shard's JSON and trace too, even if a shard failed before writing its blob.
if [[ -n ${TEST_UNDECLARED_OUTPUTS_DIR:-} ]]; then
  missing=0
  for name in "${names[@]}"; do
    if [[ -s $logs/$name-blob/$name.zip ]]; then
      mv -- "$logs/$name-blob/$name.zip" "$blobs/"
    else
      printf 'No Playwright blob report from %s\n' "$name" >&2
      missing=1
    fi
  done
  if ((missing == 0)); then
    reporters=json
    if [[ -n ${XML_OUTPUT_FILE:-} ]]; then reporters+=,junit; fi
    PLAYWRIGHT_JSON_OUTPUT_FILE=$TEST_UNDECLARED_OUTPUTS_DIR/playwright-report.json \
      PLAYWRIGHT_JUNIT_OUTPUT_FILE=${XML_OUTPUT_FILE:-} PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 \
      bunx playwright merge-reports --reporter="$reporters" "$blobs" || {
        if ((status == 0)); then status=1; fi
      }
  elif ((status == 0)); then
    status=1
  fi
fi
exit "$status"
