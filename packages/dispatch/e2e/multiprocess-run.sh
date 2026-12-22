#!/usr/bin/env bash
# //packages/dispatch:e2e_multiprocess: Playwright runs against the harness's Postgres in
# Docker. First the two-builds rows, with Dispatch B serving the previous release's dashboard and
# the retention build on DISPATCH_E2E_RETENTION_BUILD (no DISPATCH_E2E_PG_STALL_DIR: only the stall
# row reads it); then two independent one-worker shards of the dashboard against two server
# processes, both serving this tree's dashboard; then a sign-in across them, which names its one spec: the same OIDC profile also
# selects the verified GitHub specs, which //packages/dispatch:e2e_verified_github runs with the
# webhook listener and the signed-IAP server they need. e2e/playwright.config.ts runs the
# two-builds spec only in a run that names a B.
#
#   e2e/multiprocess-run.sh
#
# Where RUNNER_TEMP reaches the target (dispatch-browser.yaml's multiprocess job passes it with
# --test_env), that job's steps prepared what the runs read: the previous release under
# $RUNNER_TEMP/dispatch-previous, and the retention build and the stall directory it passes as
# DISPATCH_E2E_RETENTION_BUILD and DISPATCH_E2E_PG_STALL_DIR. Otherwise the target prepares them
# itself, under its own $TEST_TMPDIR, computing the same values that job's steps did: the previous
# release with packages/envoy/scripts/dispatch-build-prepare.sh (the newest legion-envoy-v* release
# in main's history; a verified copy of a DISPATCH_BUILD_CACHE entry, else the build), the retention
# pair with e2e/tools/retention-pair.ts (the last line of its report), and a stall directory of
# its own.
#
# Each run writes its Playwright output under e2e/test-results/e2e_multiprocess/<run> (--output,
# which Playwright resolves from this package): a run empties its output directory when it starts.
#
# Run from packages/dispatch, as the target runs it (bazel/sh/checkout.sh --in packages/dispatch).
# DISPATCH_E2E_WEB_DIST names the dashboard, or a local run uses web/dist. Playwright runs through
# `bun x`, the bun the target declares (its bun tool), never a `bunx` of the machine's.
set -euo pipefail

output=e2e/test-results/e2e_multiprocess
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  previous=$RUNNER_TEMP/dispatch-previous
else
  : "${TEST_TMPDIR:?e2e/multiprocess-run.sh prepares its builds under TEST_TMPDIR, which Bazel sets}"
  previous=$TEST_TMPDIR/dispatch-previous
  ../envoy/scripts/dispatch-build-prepare.sh prepare previous "$previous"
  report=$TEST_TMPDIR/retention-pair.txt
  set +o pipefail
  bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:-web/dist}" --b "$previous/web" \
    --out "$TEST_TMPDIR/dispatch-retention" | tee "$report"
  status=${PIPESTATUS[0]}
  set -o pipefail
  [[ "$status" -eq 0 ]] || exit "$status"
  DISPATCH_E2E_RETENTION_BUILD=$(tail -n 1 "$report")
  export DISPATCH_E2E_RETENTION_BUILD
  export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
fi

env -u DISPATCH_E2E_PG_STALL_DIR DISPATCH_E2E_WEB_DIST_B="$previous/web" \
  bun run e2e:multiprocess:run -- --output "$output/two-builds" two-builds.multiprocess
# Each dashboard shard is a separate Playwright run: its global setup starts two Dispatch
# processes and its own Postgres. Playwright rejects two workers inside one two-process run.
# Give each shard its own stall library directory, test output and Bazel report directory, so
# neither can replace the other's files.
stall_root=
if [[ -n "${DISPATCH_E2E_PG_STALL_DIR:-}" ]]; then
  mkdir -p "$DISPATCH_E2E_PG_STALL_DIR"
  stall_root=$(mktemp -d "$DISPATCH_E2E_PG_STALL_DIR/multiprocess.XXXXXXXX")
  mkdir -p "$stall_root/1" "$stall_root/2"
fi
pids=()
cleanup_dashboard() {
  for pid in "${pids[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  for pid in "${pids[@]}"; do
    wait "$pid" 2>/dev/null || true
  done
  if [[ -n "$stall_root" ]]; then rm -rf -- "$stall_root"; fi
}
trap cleanup_dashboard EXIT
cancelled=0
trap 'exit 143' TERM
for shard in 1 2; do
  shard_env=()
  if [[ -n "$stall_root" ]]; then
    shard_env+=("DISPATCH_E2E_PG_STALL_DIR=$stall_root/$shard")
  fi
  if [[ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]]; then
    report_dir="$TEST_UNDECLARED_OUTPUTS_DIR/dashboard-shard-$shard"
    mkdir -p "$report_dir"
    shard_env+=("TEST_UNDECLARED_OUTPUTS_DIR=$report_dir")
  fi
  # Do not run EXIT cleanup between starting a shard and saving its PID.
  trap 'cancelled=1' TERM
  env "${shard_env[@]}" \
    bun run e2e:multiprocess:run -- --output "$output/two-processes-$shard" --shard="$shard/2" &
  pids+=("$!")
  trap 'exit 143' TERM
  if ((cancelled)); then exit 143; fi
done
dashboard_status=0
for i in "${!pids[@]}"; do
  wait "${pids[i]}" || {
    printf 'dashboard shard %s/2 failed (status %s)\n' "$((i + 1))" "$?" >&2
    dashboard_status=1
  }
done
pids=()
cleanup_dashboard
trap - EXIT TERM
if ((dashboard_status != 0)); then exit "$dashboard_status"; fi
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc \
  NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
  bun x playwright test --config e2e/playwright.config.ts --output "$output/sign-in" \
  e2e/signin.multiprocess.e2e.ts
