#!/usr/bin/env bash
# The visual leg of the Dispatch browser suite: the one stack its run needs, and
# packages/dispatch/e2e/visual-run.sh, which starts that stack on the host and runs Playwright
# against the baselines inside the pinned container.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-visual-suite.sh <connections>
#
# The target //packages/dispatch:e2e_visual runs it on the runner, through
# .github/scripts/dispatch-browser-target.sh, which placed the binaries, the dashboard and the
# contracts' dist in the checkout, from packages/dispatch, which is where e2e/visual-run.sh is run
# from below. <connections> is the connection limit the stack's Postgres must allow, the
# configuration's fixed DISPATCH_E2E_PG_CONNECTIONS; it becomes DISPATCH_E2E_PG_CONNECTIONS below.
# The run writes its JSON report where dispatch-browser-target.sh names it
# (PLAYWRIGHT_JSON_OUTPUT_FILE) and a failed row's shots and trace under
# $TEST_UNDECLARED_OUTPUTS_DIR/test-results, both of which Bazel keeps as the target's
# test.outputs/.
#
# Run from packages/dispatch under bazel test, through dispatch-browser-target.sh:
#   bazel test --config=ci <the flags of .github/ci/configurations.json's browser-visual> \
#     //packages/dispatch:e2e_visual
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-visual-suite.sh takes the stack's connection limit:" \
    ".github/scripts/dispatch-browser-visual-suite.sh <connections>. It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || usage "$@"
connections=$1

# The stack's run directory is made under TMPDIR, the test's own, which dispatch-browser-target.sh
# exported.
#
# e2e/harness-postgres.ts starts one pgvector image with pg_textsearch 1.5.1 preloaded per stack
# (.github/ci-images.yaml's pgvector-textsearch row). The shard and alone legs take their stacks'
# PostgreSQL out of the image they run in (DISPATCH_E2E_PG_BIN) instead, which is no route here:
# this leg runs on the runner and only its Playwright command is in a container.
export DISPATCH_E2E_PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# One stack, which e2e/visual-run.sh starts on the host and stops however it ends: the
# Playwright run inside the container reads DISPATCH_E2E_REUSE_SERVERS=1 among that
# stack's variables and starts none of its own. Each project of the two runs one
# worker (e2e/playwright.config.ts), since two comparisons drawing at once on one
# machine is the contention that makes one read a half-drawn frame, so a second stack
# would stand idle.
#
# The reporters are named, as the shard legs name theirs: a `--reporter` on the command line
# replaces the config's list, so `./e2e/failure-reporter.ts` is named beside `list` and `json`.
e2e/visual-run.sh --reporter=list,json,./e2e/failure-reporter.ts --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
