#!/usr/bin/env bash
# //packages/dispatch:e2e_multiprocess: four concurrent Playwright runs, each with two Dispatch
# processes and its own Postgres. The two-builds run serves the previous release's dashboard on B;
# two dashboard shards serve this tree on both processes; the OIDC run names the sign-in spec
# alone, leaving the verified GitHub specs to //packages/dispatch:e2e_verified_github.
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
# DISPATCH_E2E_WEB_DIST names the dashboard, or a local run uses web/dist.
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

# Only the dashboard selection contains the disk-stall row. Its two shards must not share the
# marker file, even though each shard starts its own database.
stall_root=
if [[ -n "${DISPATCH_E2E_PG_STALL_DIR:-}" ]]; then
  mkdir -p "$DISPATCH_E2E_PG_STALL_DIR"
  stall_root=$(mktemp -d "$DISPATCH_E2E_PG_STALL_DIR/multiprocess.XXXXXXXX")
  mkdir -p "$stall_root/1" "$stall_root/2"
fi
pids=()
phases=()
stop_runs() {
  for pid in "${pids[@]}"; do
    kill -TERM "$pid" 2>/dev/null || true
  done
  for pid in "${pids[@]}"; do
    wait "$pid" 2>/dev/null || true
  done
}
trap 'if [[ -n "$stall_root" ]]; then rm -rf -- "$stall_root"; fi' EXIT
# Bash can run a trap after launch but before the next command records $!.
# Remember the signal until all runners can be signalled and reaped.
interrupted=0
trap 'interrupted=130' INT
trap 'interrupted=143' TERM

# A single Playwright worker would otherwise accept a caller's database in place of its own.
unset DATABASE_URL DISPATCH_E2E_REUSE_SERVERS DISPATCH_E2E_PG_STALL_DIR \
  DISPATCH_E2E_WEB_DIST_B DISPATCH_E2E_BINARY_B DISPATCH_E2E_SIGNIN DISPATCH_E2E_EMBEDDER
export DISPATCH_E2E_PROCESSES=2

run_phase() {
  local phase=$1 report=$2
  shift 2
  if [[ -n "$report" && -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]]; then
    export TEST_UNDECLARED_OUTPUTS_DIR="$TEST_UNDECLARED_OUTPUTS_DIR/$report"
    mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR"
  fi
  # Replace the background shell so the launcher can signal Playwright itself for stack cleanup.
  export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
  exec node node_modules/@playwright/test/cli.js test --config e2e/playwright.config.ts \
    --output "$output/$phase" "$@"
}

DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_WEB_DIST_B="$previous/web" \
  run_phase two-builds two-builds two-builds.multiprocess &
pids+=("$!")
phases+=(two-builds)
for shard in 1 2; do
  DISPATCH_E2E_EMBEDDER=1 DISPATCH_E2E_PG_STALL_DIR="${stall_root:+$stall_root/$shard}" \
    run_phase "two-processes-$shard" "dashboard-shard-$shard" --shard="$shard/2" &
  pids+=("$!")
  phases+=("two-processes-$shard")
done
# Keep the sign-in JSON at Bazel's canonical report path for existing readers.
DISPATCH_E2E_SIGNIN=oidc run_phase sign-in "" e2e/signin.multiprocess.e2e.ts &
pids+=("$!")
phases+=(sign-in)

trap 'stop_runs; exit 130' INT
trap 'stop_runs; exit 143' TERM
if ((interrupted != 0)); then
  stop_runs
  exit "$interrupted"
fi

status=0
for index in "${!pids[@]}"; do
  wait "${pids[$index]}" || {
    phase_status=$?
    printf 'e2e/multiprocess-run.sh: %s failed (status %d)\n' "${phases[$index]}" "$phase_status" >&2
    status=1
  }
  unset 'pids[index]'
done
exit "$status"
