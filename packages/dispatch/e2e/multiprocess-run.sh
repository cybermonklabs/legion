#!/usr/bin/env bash
# //packages/dispatch:e2e_multiprocess runs the two-builds rows with the pinned release's
# dashboard as B, two concurrent one-worker dashboard shards, then the cross-process sign-in.
# Each run starts its own stack with the declared Chromium. If the caller names neither
# PostgreSQL provider, the target uses the declared PostgreSQL tree in PGBIN.
#
# The argument is the previous release directory (web/ beside COMMIT), either an absolute
# path or its path in TEST_SRCDIR. Retention and stall files stay under TEST_TMPDIR.
# The retention tool compares the declared pair. If that pair requires a walk of older
# releases, the tool fails: the copy of the target's files has no git history.
#
# Each run gets its own Playwright output directory under the test's undeclared outputs.
# Run from packages/dispatch. DISPATCH_E2E_WEB_DIST names A's dashboard, or use web/dist.
set -euo pipefail

if (($# != 1)); then
  echo "usage: e2e/multiprocess-run.sh <previous release: a runfiles path, or an absolute directory>" >&2
  exit 2
fi
case $1 in
  /*) previous=$1 ;;
  *)
    runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
    [[ -n "$runfiles" ]] || { echo "e2e/multiprocess-run.sh: $1 is a runfiles path, and neither TEST_SRCDIR nor RUNFILES_DIR names the runfiles" >&2; exit 2; }
    previous=$runfiles/$1
    ;;
esac
[[ -d "$previous/web" && -f "$previous/COMMIT" ]] ||
  { echo "e2e/multiprocess-run.sh: $previous holds no web/ beside a COMMIT, so it is no build of build-dispatch-build.sh" >&2; exit 2; }
: "${TEST_TMPDIR:?e2e/multiprocess-run.sh keeps its retention pair and stall directory under TEST_TMPDIR, which Bazel sets}"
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
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_multiprocess}

report=$TEST_TMPDIR/retention-pair.txt
set +o pipefail
bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:-web/dist}" --b "$previous/web" \
  --out "$TEST_TMPDIR/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -o pipefail
if [[ "$status" -ne 0 ]]; then
  echo "e2e/multiprocess-run.sh: retention-pair.ts exited $status: could not pair the pinned previous release $(cat "$previous/COMMIT") with this tree's dashboard; see the report above" >&2
  exit "$status"
fi
DISPATCH_E2E_RETENTION_BUILD=$(tail -n 1 "$report")
export DISPATCH_E2E_RETENTION_BUILD
export DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall"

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
  bunx playwright test --config e2e/playwright.config.ts --output "$output/sign-in" \
  e2e/signin.multiprocess.e2e.ts
