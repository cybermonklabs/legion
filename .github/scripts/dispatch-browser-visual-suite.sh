#!/usr/bin/env bash
# The visual leg of the Dispatch browser suite: the one stack its run needs, and
# packages/dispatch/e2e/visual-run.sh, which starts that stack on the host and runs Playwright
# against the baselines inside the pinned container.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-visual-suite.sh <connections>
#
# The visual job's Bazel target, //packages/dispatch:e2e_visual, runs it from the step "Browser-test
# dispatch dashboard against its baselines" of .github/workflows/dispatch-browser.yaml's visual
# job, which pulled that container in an earlier step. <connections> is the connection limit the
# stack's Postgres must allow, which the visual job's own step "Read the connections the visual
# stack's Postgres must allow" reads outside this step's budget and the step passes to the target
# with --test_env; it becomes DISPATCH_E2E_PG_CONNECTIONS below. Where DISPATCH_E2E_VISUAL_UPDATE
# is `1`, it passes `--update-snapshots` to e2e/visual-run.sh: only the target-by-name step of a
# workflow_dispatch run of ci.yaml with visual-update set to true passes it so
# (.github/ci-notes/dispatch-browser.md#a-dispatch-that-updates-visual-baselines). Any other
# value but an empty one, and any argument count but one, is refused before anything starts.
# The step keeps its own `timeout-minutes` and its working directory, packages/dispatch, which is
# where e2e/visual-run.sh is run from below.
# $RUNNER_TEMP holds the stack's run directory. $GITHUB_WORKSPACE holds the report, because that
# checkout is mounted into the Playwright container and $RUNNER_TEMP is not.
#
# Run from packages/dispatch, with $RUNNER_TEMP and $GITHUB_WORKSPACE set:
#   ../../.github/scripts/dispatch-browser-visual-suite.sh 100
#   DISPATCH_E2E_VISUAL_UPDATE=1 ../../.github/scripts/dispatch-browser-visual-suite.sh 100
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-visual-suite.sh takes the stack's connection limit, and" \
    "DISPATCH_E2E_VISUAL_UPDATE empty or 1: .github/scripts/dispatch-browser-visual-suite.sh" \
    "<connections>. It was given: $* (DISPATCH_E2E_VISUAL_UPDATE=${DISPATCH_E2E_VISUAL_UPDATE:-})"
  exit 1
}

[ "$#" -eq 1 ] || usage "$@"
update=()
case "${DISPATCH_E2E_VISUAL_UPDATE:-}" in
  "") ;;
  1) update=(--update-snapshots) ;;
  *) usage "$@" ;;
esac
connections=$1

# Keep the stack's run directory in $RUNNER_TEMP. TMPDIR and that stack's Postgres image are
# exported here, not in the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-visual-review-its-docker-run-and-its-budgets gives.
export TMPDIR="$RUNNER_TEMP"
# e2e/harness-postgres.ts starts one pgvector image with pg_textsearch 1.5.1 preloaded per stack
# (.github/ci-images.yaml's pgvector-textsearch row). The shard and alone jobs use PostgreSQL
# from their own image (DISPATCH_E2E_PG_BIN). This job runs on the runner and only its Playwright
# command is in a container.
export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:769c2693efe456e6c27ad4f1a587a09b0bb921263051fbab0bfacced217425e7
# Read in the step above, outside this step's budget (e2e/harness-postgres.ts).
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# One stack, which e2e/visual-run.sh starts on the host and stops however it ends: the
# Playwright run inside the container reads DISPATCH_E2E_REUSE_SERVERS=1 among that
# stack's variables and starts none of its own. Each project of the two runs one
# worker (e2e/playwright.config.ts), since two comparisons drawing at once on one
# machine is the contention that makes one read a half-drawn frame, so a second stack
# would stand idle.
export DISPATCH_E2E_REPORT_TAG=@job-visual
bash "$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-record-blob.sh" "$GITHUB_WORKSPACE" visual "" \
  e2e/visual-run.sh --add-reporter=blob "${update[@]}"
