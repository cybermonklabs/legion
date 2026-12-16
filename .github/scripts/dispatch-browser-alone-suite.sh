#!/usr/bin/env bash
# One alone target of the Dispatch browser suite, `//packages/dispatch:e2e_<project>`: the
# Playwright run of one unsharded project one row at a time, the blob report and row count ci-ok's
# browser row accounting owes it (packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts), and
# the memory and CPU sampler this run starts and reads back.
#
#   .github/scripts/dispatch-browser-alone-suite.sh <project>
#
# <project> is the target's Playwright project, its `e2e-project` tag, one of the three `-alone`
# ones or `chromium-bus`: it is the `--project` the run takes, and it names the blob report the run
# writes, the row count file beside it and the title of the sampler's readings.
#
# What Bazel built for the target reaches it in the variables
# .github/scripts/dispatch-browser-built-inputs.sh exports, which the target's command runs first:
# the web dist, the server run-server.sh executes, the directory whose natsd the `chromium-bus`
# stack starts (packages/dispatch/e2e/harness-bus.ts) and the connections the stack's Postgres
# must allow. These projects select no row of broker-approval.e2e.ts, so this run starts no
# run-broker.sh (packages/dispatch/e2e/harness-real-broker.ts).
#
# The target sets the working directory to packages/dispatch, the root the Playwright config path
# and the reporter path below are read from, and bounds the run's time. The run writes under a
# short private directory and keeps its report and record in Bazel's undeclared outputs.
#
# Run from packages/dispatch with the built-input variables and TEST_UNDECLARED_OUTPUTS_DIR set:
#   ../../.github/scripts/dispatch-browser-alone-suite.sh webkit-alone
# CI runs it in ci.yaml's test-browser legs, in the browser image's container.
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-alone-suite.sh takes this target's Playwright project:" \
    ".github/scripts/dispatch-browser-alone-suite.sh <project>. It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || usage "$@"
project=$1
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
target="e2e_${project//-/_}"
# A short directory of the target's own under /tmp, not $TEST_TMPDIR: each stack's Postgres serves
# on a unix socket in the run directory, whose path holds at most 107 bytes
# (e2e/harness-postgres.ts's socketPathLimit), and $TEST_TMPDIR's path alone can pass that, as
# in a test job's container (172 bytes for the template's socket at e9e95219). A directory, not
# a link, since the harness resolves its paths; it goes when this script exits, after the record
# below is kept.
work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
report=${TEST_UNDECLARED_OUTPUTS_DIR:?the suite writes its report under TEST_UNDECLARED_OUTPUTS_DIR, which Bazel sets}
record=$work/dispatch-e2e-record
# $work holds everything this run writes, the run directory the stack pool makes (mkdtempSync in
# os.tmpdir(), in e2e/harness-pool.ts's startPool) among it, which the record below collects.
export TMPDIR="$work"
# The row count's directory beside the blob report, and the record.
mkdir -p "$report/rows" "$record"
# The sampler, started as a background process of this script's shell and killed by the trap
# below. It writes memory-samples.txt and cpu-samples.txt into the record, and the reading at the
# end of this script takes them from there.
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true; rm -rf -- "$work"' EXIT
# The browser image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's
# binaries provider: initdb and pg_ctl live in that directory alone, and a target inside a
# container has no docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
# The blob report ci-ok's browser row accounting owes this target, named for its project.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
# `--project` and `--workers=1` are the whole selection, and the first of them selects this
# target's rows and nothing else.
#
# `--workers=1` says the thing the measurement rests on instead of leaning on a
# default. The configuration's own default is the same one worker (the top-level
# `packages/dispatch/e2e/playwright.config.ts#workers: 1`), so this run is green with or without the
# flag today; what the flag adds is that the run stays one worker wide if that default
# ever moves. A wider count is refused rather than measured: `packages/dispatch/e2e/main-thread-hold.ts#refuseASharedRun` fails every row that calls `measureDraw` when
# `config.workers` is above one, printing the one-worker command that fixes it. So the
# guard is what makes the reading honest, and this line is what says what the run is:
# one project, one row at a time, on a machine with nothing else on it.
#
# `list` beside `blob`: the blob reporter prints nothing, and this run's row count is read from
# the list reporter's `Running N tests using M workers` line. No `--shard`: these projects are
# not sharded, which is the whole reason they have targets of their own.
#
# `./e2e/failure-reporter.ts` beside them, named here for the reason dispatch-browser-shard-suite.sh
# gives: a `--reporter` on the command line replaces the config's list, so a run that did not
# name it would record no row and keep its run directory whether it passed or failed.
#
# The suite's own status is carried in a file rather than in `$?` or in PIPESTATUS,
# for the reason dispatch-browser-shard-suite.sh gives at length, and its traces under
# e2e/test-results/<target> (`--output`), for the reason that script gives too.
rm -f "$work/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" bunx playwright test --config e2e/playwright.config.ts --project="$project" --workers=1 --output "e2e/test-results/$target" --reporter=list,blob,./e2e/failure-reporter.ts 2>&1 ||
    echo "$?" > "$work/suite-status"; } | tee "$work/playwright-log.txt"
status=0
[ ! -f "$work/suite-status" ] || status=$(cat "$work/suite-status")
kill "$sampler" 2>/dev/null || true
# The row count this run printed, in a directory of its own beside the blob report.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/alone-$project.txt"
# The sampler's two readings, titled with this project so a run's notices say which
# machine each is from. After the suite and before the exit below, so this script still
# ends on the suite's own status.
"$root/.github/scripts/dispatch-browser-samples.sh" report "$record" "$project"
# What the run left behind, collected into the record, and the record kept beside the report.
# Neither changes how the target ends.
"$root/.github/scripts/dispatch-browser-alone-record.sh" "$work" ||
  echo "dispatch-browser-alone-suite: the record of what the run left behind is incomplete"
cp -R "$record" "$report/record" ||
  echo "dispatch-browser-alone-suite: could not keep the record beside the report"
exit "$status"
