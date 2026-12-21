#!/usr/bin/env bash
# //packages/dispatch:e2e_multiprocess: Playwright runs against stacks of the harness's own, whose
# Postgres starts from the PostgreSQL 18 tree the target declares. Its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). First the two-builds rows, with
# Dispatch B serving the previous release's dashboard and the retention build on
# DISPATCH_E2E_RETENTION_BUILD (no DISPATCH_E2E_PG_STALL_DIR: only the stall row reads it); then two
# independent one-worker dashboard shards against two server processes, both serving this tree's
# dashboard; then a sign-in across them, which names its one spec. The same OIDC profile also
# selects the verified GitHub specs, which //packages/dispatch:e2e_verified_github runs with the
# webhook listener and the signed-IAP server they need. e2e/playwright.config.ts runs the
# two-builds spec only in a run that names a B.
#
#   e2e/multiprocess-run.sh <previous release>
#
# <previous release> is the directory packages/envoy/scripts/build-dispatch-build.sh writes for the
# previous release dispatch-build-pins.txt pins (PREVIOUS_RELEASE_COMMIT): its web/ beside its
# COMMIT. The target names //packages/envoy/scripts:dispatch_previous_release, a Bazel build of that
# commit, by its runfiles path under TEST_SRCDIR or RUNFILES_DIR; an absolute path is read as it is.
# The retention pair comes from e2e/tools/retention-pair.ts over this tree's dashboard and
# that release's (the last line of its report), and the stall directory is under $TEST_TMPDIR.
# The tool walks the release tags of the repository's history for a retention pair only where the
# given pair lacks a witness, a lazy file of one side the other does not hold (e2e/two-builds-pair.ts):
# where the two dists are one build, or differ only in their entry chunks. A release this tree has
# moved on from holds witnesses both ways, so the walk does not run; a copy of the target's files
# holds no history, so where it would, it fails, and this script fails with it, naming the pair.
# Both dists are runfiles, each file a link, which readDist reads as the file it names.
#
# Each run writes its Playwright output under a directory of its own beneath the target's undeclared
# outputs, $TEST_UNDECLARED_OUTPUTS_DIR/test-results/<run> (--output), which Bazel keeps with the
# result; a run empties its output directory when it starts.
#
# Each Chromium preloads e2e/chromium-netlink.c (e2e/chromium-network.ts), which refuses its
# NETLINK_ROUTE socket so host network changes do not fail its requests.
#
# Run from packages/dispatch, as the target runs it (bazel/bun/runner.sh, directory
# packages/dispatch). DISPATCH_E2E_WEB_DIST names the dashboard, or a local run uses web/dist.
# A local run also supplies the previous release directory, TEST_TMPDIR and PGBIN.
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
: "${PGBIN:?e2e/multiprocess-run.sh starts each stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_multiprocess}

report=$TEST_TMPDIR/retention-pair.txt
set +o pipefail
bun e2e/tools/retention-pair.ts --a "${DISPATCH_E2E_WEB_DIST:-web/dist}" --b "$previous/web" \
  --out "$TEST_TMPDIR/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -o pipefail
if [[ "$status" -ne 0 ]]; then
  echo "e2e/multiprocess-run.sh: retention-pair.ts exited $status while comparing this tree's dashboard with pinned release $(cat "$previous/COMMIT")" >&2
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
  env "${shard_env[@]}" \
    bun run e2e:multiprocess:run -- --output "$output/two-processes-$shard" --shard="$shard/2" &
  pids+=("$!")
done
dashboard_status=0
for pid in "${pids[@]}"; do
  wait "$pid" || dashboard_status=1
done
pids=()
cleanup_dashboard
trap - EXIT
if ((dashboard_status != 0)); then exit "$dashboard_status"; fi
DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc \
  NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
  bunx playwright test --config e2e/playwright.config.ts --output "$output/sign-in" \
  e2e/signin.multiprocess.e2e.ts
