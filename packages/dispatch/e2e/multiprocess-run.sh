#!/usr/bin/env bash
# //packages/dispatch:e2e_multiprocess: two independent one-worker dashboard shards, each
# against two server processes serving this tree's dashboard and its own Postgres, followed
# by a sign-in across two processes. The sign-in run names its one spec: the same OIDC
# profile also selects the specs that //packages/dispatch:e2e_verified_github runs with
# the webhook listener and signed-IAP server they need.
# Keep the caller's PostgreSQL provider. If the caller names neither an image nor
# a bin directory, the target supplies PostgreSQL via PGBIN.
#
#   e2e/multiprocess-run.sh
#
# The stall row of the dashboard run reads DISPATCH_E2E_PG_STALL_DIR. Where RUNNER_TEMP reaches the
# target (dispatch-browser.yaml's multiprocess job passes it with --test_env), that job's steps
# made the stall directory and pass it as DISPATCH_E2E_PG_STALL_DIR. Otherwise the target makes
# one of its own under its $TEST_TMPDIR.
#
# Each run writes its Playwright output under e2e/test-results/e2e_multiprocess/<run> (--output,
# which Playwright resolves from this package): a run empties its output directory when it starts.
#
# Run from packages/dispatch, as the target runs it (bazel/sh/checkout.sh --in packages/dispatch).
# DISPATCH_E2E_WEB_DIST names the dashboard, or a local run uses web/dist.
set -euo pipefail

if [[ -z "${DISPATCH_E2E_PG_IMAGE:-}" && -z "${DISPATCH_E2E_PG_BIN:-}" ]]; then
  if [[ -z "${PGBIN:-}" ]]; then
    echo "e2e/multiprocess-run.sh: set DISPATCH_E2E_PG_IMAGE or DISPATCH_E2E_PG_BIN, or run with the Bazel tool (PGBIN)" >&2
    exit 2
  fi
  for program in initdb pg_ctl psql pg_dump pg_restore; do
    if [[ ! -f "$PGBIN/$program" || ! -x "$PGBIN/$program" ]]; then
      echo "e2e/multiprocess-run.sh: declared PostgreSQL executable is missing or not executable: $PGBIN/$program" >&2
      exit 2
    fi
  done
  export DISPATCH_E2E_PG_BIN=$PGBIN
fi

output=e2e/test-results/e2e_multiprocess
if [[ -z "${RUNNER_TEMP:-}" ]]; then
  : "${TEST_TMPDIR:?e2e/multiprocess-run.sh makes its stall directory under TEST_TMPDIR, which Bazel sets}"
  export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"
fi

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
  bunx playwright test --config e2e/playwright.config.ts --output "$output/sign-in" \
  e2e/signin.multiprocess.e2e.ts
