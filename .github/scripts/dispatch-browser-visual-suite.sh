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
# After the run it holds the rows the list reporter gave a final result to the count that `--list`
# prints for the leg's selection (dispatch-browser-list-rows.sh), and fails where they differ,
# where the listing failed, or where no row passed or was flaky, which is a run whose every row
# skipped itself because DISPATCH_E2E_VISUAL_SEED did not reach it; a failed run keeps its own
# status.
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
root=$(cd "$(dirname "$0")/../.." && pwd)

# The stack's run directory is made under TMPDIR, the test's own, which dispatch-browser-target.sh
# exported.
#
# pgvector, the copy in ghcr.io/cybermonklabs/legion/ci (.github/ci-images.yaml),
# started per stack by e2e/harness-postgres.ts. The shard and alone legs take their
# stacks' PostgreSQL out of the image they run in (DISPATCH_E2E_PG_BIN) instead, which
# is no route here: this leg runs on the runner and only its Playwright command is in
# a container.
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
#
# The leg's selection: the configuration and its two visual projects, which the run and the
# `--list` below both take from here. e2e/visual-run.sh, a person's command as well as this leg's,
# names the same two before the arguments it is given, and Playwright reads a configuration or a
# project named twice as once. The listing runs on the host, where no row runs and the
# container's environment changes no project and no row. A filter added to the run's command
# alone, here or in e2e/visual-run.sh, leaves rows that the listing counts and the run does not
# report.
selection=(--config e2e/playwright.config.ts --project=visual --project=visual-phone)
# The run's output goes to the log as before and to a file the row check reads; its status is
# carried in a file, for the reason dispatch-browser-shard-suite.sh gives.
rm -f "$TEST_TMPDIR/suite-status"
{ e2e/visual-run.sh "${selection[@]}" --reporter=list,json,./e2e/failure-reporter.ts \
    --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" 2>&1 || echo "$?" > "$TEST_TMPDIR/suite-status"; } |
  tee "$TEST_TMPDIR/playwright-log.txt"
status=0
[ ! -f "$TEST_TMPDIR/suite-status" ] || status=$(cat "$TEST_TMPDIR/suite-status")
# The listing runs Playwright through the target's own Bun (`bun x`), as the shard, alone and
# multiprocess legs do: the target holds no bunx. Its own status goes to the row check, which fails
# a listing that failed whatever it printed first.
listed=0
bun x playwright test "${selection[@]}" --list --reporter=list > "$TEST_TMPDIR/playwright-list.txt" || listed=$?
rows_status=0
"$root/.github/scripts/dispatch-browser-list-rows.sh" visual "$TEST_TMPDIR/playwright-log.txt" \
  "$TEST_TMPDIR/playwright-list.txt" "$listed" || rows_status=$?
# A failed run ends the leg on its own status, so the row check never turns it green; a run that
# passed ends it on the row check's.
[ "$status" -ne 0 ] || status=$rows_status
exit "$status"
