#!/usr/bin/env bash
# One `-alone` leg of the Dispatch browser suite: the stack's binaries, the Playwright run of
# one unsharded project one row at a time, the row count the merge job reads, and the memory and
# CPU sampler this leg starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-alone-suite.sh <project> <connections>
#
# <project> is this leg's Playwright project, the alone job's `${{ matrix.project }}`, one of
# the three `-alone` ones or `chromium-bus`: it is the `--project` the run takes, and it names the
# blob report this leg writes, the row count file beside it and the title of the sampler's
# readings. `chromium-bus` receives the declared Bazel natsd as its third argument;
# the existing harness reads it through DISPATCH_E2E_BROKER_BIN_DIR.
# <connections> is the connection limit the stack's Postgres must allow, which the binaries job
# reads and hands on as `${{ needs.binaries.outputs.connections }}`, because this job's container
# has no Go to compute it with; it becomes DISPATCH_E2E_PG_CONNECTIONS below.
#
# Both are arguments rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives.
#
# The step keeps its own `timeout-minutes` and its working directory, packages/dispatch, which
# is the root the Playwright config path and the reporter path below are read from.
#
# It reads two variables the runner sets for every step: $RUNNER_TEMP, under which this leg's
# reports, record and run directory are written, and $GITHUB_WORKSPACE, the checkout the sampler
# and the stack's binaries are read from.
#
# Run from packages/dispatch, with $RUNNER_TEMP and $GITHUB_WORKSPACE set:
#   ../../.github/scripts/dispatch-browser-alone-suite.sh webkit-alone 100
# CI runs it in dispatch-browser.yaml's alone job, at the step "Browser-test dispatch dashboard
# (${{ matrix.project }})".
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-alone-suite.sh takes this leg's Playwright project and the" \
    "stack's connection limit: .github/scripts/dispatch-browser-alone-suite.sh <project>" \
    "<connections> [<natsd>]. It was given: $*"
  exit 1
}

[ "$#" -eq 2 ] || [ "$#" -eq 3 ] || usage "$@"
project=$1
connections=$2

outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the retained outputs directory}
# Short paths preserve the native provider's Unix-socket limit.
RUNNER_TEMP=$(mktemp -d "$RUNNER_TEMP/browser-alone.XXXXXX")
export RUNNER_TEMP TMPDIR="$RUNNER_TEMP"
mkdir -p "$RUNNER_TEMP/leg-report/rows" "$RUNNER_TEMP/dispatch-e2e-record" "$outputs/e2e"
# The sampler, started as a background process of this step's own shell and killed by
# the trap below, as the shard job starts and kills it. It writes memory-samples.txt
# and cpu-samples.txt into the directory it is given, which the record below is, and
# the reading at the end of this step takes them from there.
setsid "$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
stop_sampler() {
  [ -n "$sampler" ] || return 0
  local deadline=$((SECONDS + 5))
  kill -TERM -- "-$sampler" 2>/dev/null || kill "$sampler" 2>/dev/null || true
  while { kill -0 -- "-$sampler" 2>/dev/null || kill -0 "$sampler" 2>/dev/null; } &&
    [ "$SECONDS" -lt "$deadline" ]; do sleep 0.1; done
  kill -KILL -- "-$sampler" 2>/dev/null || true
  kill -KILL "$sampler" 2>/dev/null || true
  wait "$sampler" 2>/dev/null || true
  sampler=
}
finish() {
  local status=$? cleanup_status=0
  trap - EXIT
  set +e
  stop_sampler
  "$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-alone-record.sh" || cleanup_status=$?
  if [ -f "$RUNNER_TEMP/playwright-log.txt" ]; then
    cp "$RUNNER_TEMP/playwright-log.txt" "$RUNNER_TEMP/dispatch-e2e-record/" || cleanup_status=$?
  fi
  mv "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$outputs/" || cleanup_status=$?
  if [ "$cleanup_status" -eq 0 ]; then
    rm -rf -- "$RUNNER_TEMP" || cleanup_status=$?
  else
    echo "::error::alone output collection failed; diagnostics remain in $RUNNER_TEMP"
  fi
  [ "$status" -ne 0 ] || status=$cleanup_status
  exit "$status"
}
trap finish EXIT
: "${DISPATCH_E2E_PG_BIN:?prepare the unchanged browser image PostgreSQL 18 inputs}"
: "${DISPATCH_E2E_SERVER_BIN:?prepare the downloaded Dispatch executable}"
export DISPATCH_E2E_PG_CONNECTIONS=$connections
unset DISPATCH_E2E_BROKER_BIN_DIR
if [ "$project" = chromium-bus ]; then
  [ "$#" -eq 3 ] && [ -x "$3" ] || usage "$@"
  export DISPATCH_E2E_BROKER_BIN_DIR="${3%/*}"
fi
# The blob report this leg hands the merge job. Its name carries the leg, so the legs'
# reports keep their own names when the merge job downloads them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$RUNNER_TEMP/leg-report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
# `--project` and `--workers=1` are the whole selection, and the first of them selects
# this leg's rows and nothing else. Until dispatch://INFRA-1280 it did not: each
# `-alone` project named every parallel project in its `dependencies`, so this command
# carried `--no-deps`, without which Playwright would have run the whole suite here
# before this leg's own rows, and the shard jobs had run it already. Those
# `dependencies` are gone, and that flag with them.
#
# `--workers=1` says the thing the measurement rests on instead of leaning on a
# default. The configuration's own default is the same one worker (the top-level
# `packages/dispatch/e2e/playwright.config.ts#workers: 1`), so this leg is green with or without the
# flag today; what the flag adds is that the leg stays one worker wide if that default
# ever moves. A wider count is refused rather than measured: `packages/dispatch/e2e/main-thread-hold.ts#refuseASharedRun` fails every row that calls `measureDraw` when
# `config.workers` is above one, printing the one-worker command that fixes it. So the
# guard is what makes the reading honest, and this line is what says what the run is:
# one project, one row at a time, on a machine with nothing else on it.
#
# `list` beside `blob`: the blob reporter prints nothing, and this leg's row count is
# read from the list reporter's `Running N tests using M workers` line, which the merge
# job reports against the merged report's own count. No `--shard`: these projects are
# not sharded, which is the whole reason they have a job.
#
# `./e2e/failure-reporter.ts` beside them, named here for the reason dispatch-browser-shard-suite.sh
# gives: a `--reporter` on the command line replaces the config's list, so a leg that did not
# name it would record no row and keep its run directory whether it passed or failed.
#
# The suite's own status is carried in a file rather than in `$?` or in PIPESTATUS,
# for the reason dispatch-browser-shard-suite.sh gives at length.
rm -f "$RUNNER_TEMP/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" bunx playwright test --config e2e/playwright.config.ts --project="$project" --workers=1 --reporter=list,blob,./e2e/failure-reporter.ts --output "$outputs/e2e/test-results" 2>&1 ||
    echo "$?" > "$RUNNER_TEMP/suite-status"; } | tee "$RUNNER_TEMP/playwright-log.txt"
status=0
[ ! -f "$RUNNER_TEMP/suite-status" ] || status=$(cat "$RUNNER_TEMP/suite-status")
stop_sampler
# The row count this leg printed, for the merge job's first reading. It travels beside
# the blob report, in a directory of its own so that `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$RUNNER_TEMP/playwright-log.txt" |
  tail -n 1 > "$RUNNER_TEMP/leg-report/rows/alone-$project.txt"
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this step still
# ends on the suite's own status.
"$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "$project"
exit "$status"
