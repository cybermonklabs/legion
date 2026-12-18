#!/usr/bin/env bash
# One `-alone` leg of the Dispatch browser suite: the Playwright run of one project, or of one
# shard of it, one row at a time, the row count and, on a sharded leg, the two row lists the merge
# job reads, and the memory and CPU sampler this leg starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-alone-suite.sh <project> [<shard> <legs>]
#
# <project> is this leg's Playwright project, one of the three `-alone` ones or `chromium-bus`:
# it is the `--project` the run takes.
# <shard> and <legs>, given together, make this leg shard <shard> of <legs> of the project's
# rows (`--shard=<shard>/<legs>`), and its leg `<project>-shard-<shard>`; without them the leg is
# the project, unsharded. The leg is the alone job's `${{ matrix.leg }}`, and it names the blob
# report this leg writes, the row count file and the row lists beside it and the title of the
# sampler's readings.
#
# All are arguments rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives.
#
# What Bazel built for the leg reaches it in the variables
# .github/scripts/dispatch-browser-built-inputs.sh exports, which the target's command runs first:
# the web dist, the server run-server.sh executes, the directory whose natsd the `chromium-bus`
# stack starts (packages/dispatch/e2e/harness-bus.ts) and the connections the stack's Postgres
# must allow. These projects select no row of broker-approval.e2e.ts, so this leg starts no
# run-broker.sh (packages/dispatch/e2e/harness-real-broker.ts).
#
# The step keeps its own `timeout-minutes` and its working directory, packages/dispatch, which
# is the root the Playwright config path and the reporter path below are read from.
#
# A target without RUNNER_TEMP writes under a short private directory and keeps its report
# and record in Bazel's undeclared outputs. With RUNNER_TEMP, the workflow uploads them.
#
# Run from packages/dispatch with the built-input variables set:
#   ../../.github/scripts/dispatch-browser-alone-suite.sh webkit-alone
#   ../../.github/scripts/dispatch-browser-alone-suite.sh chromium-alone 1 2
# CI runs it through the leg's Bazel target (packages/dispatch/BUILD.bazel) in
# dispatch-browser.yaml's alone job, at the step "Browser-test dispatch dashboard
# (${{ matrix.leg }})".
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-alone-suite.sh takes this leg's Playwright project and, for a" \
    "sharded leg, its shard and the leg count:" \
    ".github/scripts/dispatch-browser-alone-suite.sh <project> [<shard> <legs>]." \
    "It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || [ "$#" -eq 3 ] || usage "$@"
project=$1
leg=$project
shard=()
if [ "$#" -eq 3 ]; then
  [[ "$3" =~ ^[1-9][0-9]*$ && "$2" =~ ^[1-9][0-9]*$ ]] && [ "$2" -le "$3" ] || usage "$@"
  leg="$project-shard-$2"
  shard=("--shard=$2/$3")
fi
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
target="e2e_${project//-/_}"
if [ -n "${RUNNER_TEMP:-}" ]; then
  work=$RUNNER_TEMP
  report=$RUNNER_TEMP/leg-report
else
  # A short directory of the target's own under /tmp, not $TEST_TMPDIR: each stack's Postgres serves
  # on a unix socket in the run directory, whose path holds at most 107 bytes
  # (e2e/harness-postgres.ts's socketPathLimit), and $TEST_TMPDIR's path alone can pass that, as
  # in a test job's container (172 bytes for the template's socket at e9e95219). A directory, not
  # a link, since the harness resolves its paths; it goes when this script exits, after the record
  # below is kept.
  work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
  report=${TEST_UNDECLARED_OUTPUTS_DIR:?the suite writes its report under TEST_UNDECLARED_OUTPUTS_DIR, which Bazel sets, unless RUNNER_TEMP reaches it}
fi
record=$work/dispatch-e2e-record
# $work holds everything this step writes, the run directory the stack pool
# makes (mkdtempSync in os.tmpdir(), in e2e/harness-pool.ts's startPool) among it, which is what
# the upload steps below read. TMPDIR is exported on the command line, not in this
# step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget gives.
export TMPDIR="$work"
# The two directories this step's output is sorted into, each of them one artifact
# below, as the shard job sorts its own and for the same reason: only the first line
# of a multi-line `path:` is translated into the container's own filesystem.
mkdir -p "$report/rows" "$record"
# The sampler, started as a background process of this step's own shell and killed by
# the trap below, as the shard job starts and kills it. It writes memory-samples.txt
# and cpu-samples.txt into the directory it is given, which the record below is, and
# the reading at the end of this step takes them from there.
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true; [ -n "${RUNNER_TEMP:-}" ] || rm -rf -- "$work"' EXIT
# This image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's
# binaries provider: initdb and pg_ctl live in that directory alone, and a job inside a
# container has no docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
# The blob report this leg hands the merge job. Its name carries the leg, so the legs'
# reports keep their own names when the merge job downloads them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$leg.zip"
# Where e2e/leg-rows-reporter.ts writes a sharded leg's two row lists, alone-<leg>.selection.jsonl
# and alone-<leg>.ran.jsonl: the rows/ directory the upload carries beside the blob report, as
# the shard job's groups write theirs. The merge job's reading one holds the legs of one project
# against each other (packages/dispatch/e2e/tools/leg-rows.ts), which is what sees a row of the
# project that neither leg ran or that both ran; the row count cannot. The reporter writes only
# under `--shard`: an unsharded leg has no other leg to be held against.
export DISPATCH_E2E_LEG_ROWS_DIR="$report/rows"
export DISPATCH_E2E_LEG_ROWS_LEG="alone-$leg"
# `--project` and `--workers=1` are the whole selection, with `--shard` on a sharded leg, and the
# first of them selects this leg's rows and nothing else. Until dispatch://INFRA-1280 it did not:
# each `-alone` project named every parallel project in its `dependencies`, so this command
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
# job reports against the merged report's own count. `--shard` only on a sharded leg, and it is
# Playwright's own split, by row count: this list names no `./e2e/shard-reporter.ts`, for the
# reason .github/ci-notes/dispatch-browser.md#alone-budget gives.
#
# `./e2e/failure-reporter.ts` beside them, named here for the reason dispatch-browser-shard-suite.sh
# gives: a `--reporter` on the command line replaces the config's list, so a leg that did not
# name it would record no row and keep its run directory whether it passed or failed.
#
# `./e2e/leg-rows-reporter.ts` beside them writes a sharded leg's row lists (the exports above say
# where) and leaves Playwright's split as it is.
#
# The suite's own status is carried in a file rather than in `$?` or in PIPESTATUS,
# for the reason dispatch-browser-shard-suite.sh gives at length, and its traces under
# e2e/test-results/<target> (`--output`), for the reason that script gives too.
rm -f "$work/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" bunx playwright test --config e2e/playwright.config.ts --project="$project" "${shard[@]}" --workers=1 --output "e2e/test-results/$target" --reporter=list,blob,./e2e/failure-reporter.ts,./e2e/leg-rows-reporter.ts 2>&1 ||
    echo "$?" > "$work/suite-status"; } | tee "$work/playwright-log.txt"
status=0
[ ! -f "$work/suite-status" ] || status=$(cat "$work/suite-status")
kill "$sampler" 2>/dev/null || true
# The row count this leg printed, for the merge job's first reading. It travels beside
# the blob report, in a directory of its own so that `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/alone-$leg.txt"
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this step still
# ends on the suite's own status.
"$root/.github/scripts/dispatch-browser-samples.sh" report "$record" "$leg"
# A target with directories of its own collects what its run left behind itself, as the alone
# job's step after this one does, and keeps the record beside its report. Neither changes how
# the leg ends.
if [ -z "${RUNNER_TEMP:-}" ]; then
  "$root/.github/scripts/dispatch-browser-alone-record.sh" "$work" ||
    echo "dispatch-browser-alone-suite: the record of what the run left behind is incomplete"
  cp -R "$record" "$report/record" ||
    echo "dispatch-browser-alone-suite: could not keep the record beside the report"
fi
exit "$status"
