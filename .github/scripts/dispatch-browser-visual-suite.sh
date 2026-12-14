#!/usr/bin/env bash
# The visual leg of the Dispatch browser suite: the one stack its run needs, and
# packages/dispatch/e2e/visual-run.sh, which starts that stack on the host and runs Playwright
# against the baselines inside the pinned container.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-visual-suite.sh <connections>
#
# The step "Browser-test dispatch dashboard against its baselines" of
# .github/workflows/dispatch-browser.yaml's visual job runs it, having pulled that container in
# an earlier step. <connections> is the connection limit the stack's Postgres must allow, which
# the visual job's own step "Read the connections the visual stack's Postgres must allow" reads
# outside this step's budget and hands on as `${{ steps.connections.outputs.connections }}`; it
# becomes DISPATCH_E2E_PG_CONNECTIONS below. It is an argument rather than a key of the step's
# `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives. The step keeps its own `timeout-minutes` and its working
# directory, packages/dispatch, which is where e2e/visual-run.sh is run from below.
# Where RUNNER_TEMP reaches it (dispatch-browser.yaml's visual job passes it with --test_env), the
# stack's run directory is made under $RUNNER_TEMP, whose worker logs that job uploads. A target
# RUNNER_TEMP does not reach makes it under a short directory of its own under /tmp (the shard
# suite says why) and copies the stack's logs into
# $TEST_UNDECLARED_OUTPUTS_DIR/logs at its end, which the leg keeps with the target's log. Either
# way Playwright writes under e2e/test-results/e2e_visual (--output, which e2e/visual-run.sh passes
# on): a run empties its output directory when it starts, so a shared one would lose another
# target's artifacts.
#
# Run from packages/dispatch:
#   ../../.github/scripts/dispatch-browser-visual-suite.sh 100
# CI runs it in dispatch-browser.yaml's visual job, at the step "Browser-test dispatch dashboard
# against its baselines".
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-visual-suite.sh takes the stack's connection limit:" \
    ".github/scripts/dispatch-browser-visual-suite.sh <connections>. It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || usage "$@"
connections=$1

# The run's directory holds everything this step writes, the run directory of the stack
# e2e/visual-run.sh starts among it. TMPDIR and that stack's Postgres image are
# exported on the command line, not in this step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-visual-review-its-docker-run-and-its-budgets gives.
if [ -n "${RUNNER_TEMP:-}" ]; then
  work=$RUNNER_TEMP
else
  # A short directory of the target's own under /tmp, not $TEST_TMPDIR: each stack's Postgres serves
  # on a unix socket in the run directory, whose path holds at most 107 bytes
  # (e2e/harness-postgres.ts's socketPathLimit), and $TEST_TMPDIR's path alone can pass that, as
  # in a test job's container (172 bytes for the template's socket at e9e95219). A directory, not
  # a link, since the harness resolves its paths; it goes when this script exits, after the
  # stack's logs below are kept.
  work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
fi
export TMPDIR="$work"
trap '[ -n "${RUNNER_TEMP:-}" ] || rm -rf -- "$work"' EXIT
# e2e/harness-postgres.ts starts one pgvector image with pg_textsearch 1.5.1 preloaded per stack
# (.github/ci-images.yaml's pgvector-textsearch row). The shard and alone jobs use PostgreSQL
# from their own image (DISPATCH_E2E_PG_BIN). This job runs on the runner and only its Playwright
# command is in a container.
export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
# Read in the step above, outside this step's budget (e2e/harness-postgres.ts).
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# One stack, which e2e/visual-run.sh starts on the host and stops however it ends: the
# Playwright run inside the container reads DISPATCH_E2E_REUSE_SERVERS=1 among that
# stack's variables and starts none of its own. Each project of the two runs one
# worker (e2e/playwright.config.ts), since two comparisons drawing at once on one
# machine is the contention that makes one read a half-drawn frame, so a second stack
# would stand idle.
status=0
e2e/visual-run.sh --output e2e/test-results/e2e_visual || status=$?
if [ -z "${RUNNER_TEMP:-}" ] && [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  for log in "$work"/dispatch-e2e-run-*/worker-*/log/*.log; do
    [ -f "$log" ] || continue
    worker=$(basename "$(dirname "$(dirname "$log")")")
    mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker"
    cp "$log" "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker/" || true
  done
fi
exit "$status"
