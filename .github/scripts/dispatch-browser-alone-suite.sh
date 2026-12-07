#!/usr/bin/env bash
# One `-alone` leg of the Dispatch browser suite: the Playwright run of one unsharded project one
# row at a time, its reports, and the memory and CPU sampler this leg starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-alone-suite.sh <project> <connections>
#
# The targets //packages/dispatch:e2e_<project> run it, through
# .github/scripts/dispatch-browser-target.sh --in-image, which placed the binaries, the dashboard
# and the contracts' dist in the checkout and runs this in the browser image, from
# packages/dispatch: the root the Playwright config path and the reporter path below are read
# from.
#
# <project> is this leg's Playwright project, one of the three `-alone` ones or `chromium-bus`: it
# is the `--project` the run takes, and it names the blob report this leg writes, the row count
# file beside it and the title of the sampler's readings. `chromium-bus`'s stack starts a natsd of
# its own, the one in the DISPATCH_E2E_BROKER_BIN_DIR that dispatch-browser-target.sh exports
# (packages/dispatch/e2e/harness-bus.ts). <connections> is the connection limit the stack's
# Postgres must allow, the configuration's fixed DISPATCH_E2E_PG_CONNECTIONS.
#
# It writes its reports under $TEST_UNDECLARED_OUTPUTS_DIR, as the shard legs write theirs
# (.github/scripts/dispatch-browser-shard-suite.sh's header says what each is), and the scripts it
# calls read and write under $RUNNER_TEMP, here the test's own $TEST_TMPDIR.
#
# At its end, after its record, it checks its own outputs with
# .github/scripts/dispatch-browser-own-check.sh: its blob report and the count it printed, against
# the rows that blob holds (an alone leg is not sharded and writes no row lists). The target fails
# where the Playwright run or that check failed, and ends on the run's own status where the run
# failed.
#
# Run from packages/dispatch under bazel test, through dispatch-browser-target.sh:
#   bazel test --config=ci <the flags of .github/ci/configurations.json's browser-alone> \
#     //packages/dispatch:e2e_webkit_alone
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-alone-suite.sh takes this leg's Playwright project and the" \
    "stack's connection limit: .github/scripts/dispatch-browser-alone-suite.sh <project>" \
    "<connections>. It was given: $*"
  exit 1
}

[ "$#" -eq 2 ] || usage "$@"
project=$1
connections=$2

root=$(cd "$(dirname "$0")/../.." && pwd)
out=$TEST_UNDECLARED_OUTPUTS_DIR
export RUNNER_TEMP=$TEST_TMPDIR
mkdir -p "$out/rows" "$RUNNER_TEMP/dispatch-e2e-record"
# The sampler, started as a background process of this shell and killed by the trap below, as the
# shard legs start and kill it. It writes memory-samples.txt and cpu-samples.txt into the
# directory it is given, which the record below is, and the reading at the end takes them from
# there.
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true' EXIT
# The image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's binaries
# provider: initdb and pg_ctl live in that directory alone, and a leg inside the image has no
# docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# The blob report this leg hands browser-report. Its name carries the leg, so the legs' reports
# keep their own names when browser-report gathers them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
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
# one project, one row at a time, on a machine with nothing else on it (the target is tagged
# `exclusive`, so Bazel runs no other test beside it).
#
# `list` beside `blob`: the blob reporter prints nothing, and this leg's row count is
# read from the list reporter's `Running N tests using M workers` line. `json` beside them, for
# the reason dispatch-browser-shard-suite.sh gives. No `--shard`: these projects are not sharded,
# which is the whole reason they have targets of their own.
#
# `./e2e/failure-reporter.ts` beside them, named here for the reason dispatch-browser-shard-suite.sh
# gives: a `--reporter` on the command line replaces the config's list, so a leg that did not
# name it would record no row and keep its run directory whether it passed or failed.
#
# The suite's own status is carried in a file rather than in `$?` or in PIPESTATUS,
# for the reason dispatch-browser-shard-suite.sh gives at length. Playwright runs through the
# target's own Bun (`bun x`): the browser image carries no bunx, and the target's runfiles hold
# @bun's bun alone, whose directory dispatch-browser-target.sh puts first on the container's PATH.
rm -f "$RUNNER_TEMP/suite-status"
{ bun x playwright test --config e2e/playwright.config.ts --project="$project" --workers=1 \
    --reporter=list,blob,json,./e2e/failure-reporter.ts --output "$out/test-results" 2>&1 ||
    echo "$?" > "$RUNNER_TEMP/suite-status"; } | tee "$RUNNER_TEMP/playwright-log.txt"
status=0
[ ! -f "$RUNNER_TEMP/suite-status" ] || status=$(cat "$RUNNER_TEMP/suite-status")
kill "$sampler" 2>/dev/null || true
# The row count this leg printed, in a directory of its own beside the blob report, so that
# `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$RUNNER_TEMP/playwright-log.txt" |
  tail -n 1 > "$out/rows/alone-$project.txt"
# The sampler's two readings, titled with this leg so a run's notices say which leg each is from,
# then what the run left behind, kept under the leg's record. After the suite and before the exit
# below, so this leg still ends on the suite's own status, or on its own check's where the suite
# passed.
"$root/.github/scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "$project"
"$root/.github/scripts/dispatch-browser-alone-record.sh"
cp -R "$RUNNER_TEMP/dispatch-e2e-record" "$out/record"
# Last, the own check of what this leg wrote (the header says what it reads), whatever the
# suite's status: a suite that failed keeps its own status, and one that passed takes the check's.
own=0
"$root/.github/scripts/dispatch-browser-own-check.sh" "$out" "alone-$project" || own=$?
[ "$status" -ne 0 ] || status=$own
exit "$status"
