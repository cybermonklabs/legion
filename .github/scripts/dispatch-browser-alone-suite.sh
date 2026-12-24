#!/usr/bin/env bash
# One `-alone` leg of the Dispatch browser suite, or its layout leg: the Playwright run of one
# unsharded project, the row count the merge job reads, and the memory and CPU sampler this leg
# starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-alone-suite.sh <project> [<workers>]
#
# <project> is this leg's Playwright project, the alone job's `${{ matrix.project }}`, one of
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
# the three `-alone` ones or `chromium-bus`, or the layout target's `chromium-layout`: it is the
# `--project` the run takes, and it names the blob report this leg writes, the row count file
# beside it and the title of the sampler's readings.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# the three `-alone` ones or `chromium-bus`: it is the `--project` the run takes, and it names the
# blob report this leg writes, the row count file beside it and the title of the sampler's
# readings. `chromium-bus`'s stack starts a natsd of its own, the one the binaries job built
# into the DISPATCH_E2E_BROKER_BIN_DIR exported below (packages/dispatch/e2e/harness-bus.ts).
# <connections> is the connection limit the stack's Postgres must allow, which the binaries job
# reads and hands on as `${{ needs.binaries.outputs.connections }}`, because this job's container
# has no Go to compute it with; it becomes DISPATCH_E2E_PG_CONNECTIONS below.
=======
# the three `-alone` ones or `chromium-bus`: it is the `--project` the run takes, and it names the
# blob report this leg writes, the row count file beside it and the title of the sampler's
# readings. `chromium-bus`'s stack starts a natsd of its own and applies the topology table to it
# with fixturebuckets, both the ones the binaries job built into the DISPATCH_E2E_BROKER_BIN_DIR
# exported below (packages/dispatch/e2e/harness-bus.ts).
# <connections> is the connection limit the stack's Postgres must allow, which the binaries job
# reads and hands on as `${{ needs.binaries.outputs.connections }}`, because this job's container
# has no Go to compute it with; it becomes DISPATCH_E2E_PG_CONNECTIONS below.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
#
# <workers> is the run's worker count, 1 unless given. Only the layout target gives one, 4: its
# rows call no `measureDraw`, which refuses a run of more than one worker (below), so they run on
# four workers, one stack each.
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
# CI runs it in dispatch-browser.yaml's alone job, at the step "Browser-test dispatch dashboard
# (${{ matrix.project }})", and in its layout job, at the step "Browser-test the complete
# nesting-layout specs".
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-alone-suite.sh takes this leg's Playwright project and, for" \
    "the layout target, its worker count:" \
    ".github/scripts/dispatch-browser-alone-suite.sh <project> [<workers>]. It was given: $*"
  exit 1
}

[ "$#" -eq 1 ] || [ "$#" -eq 2 ] || usage "$@"
project=$1
workers=${2:-1}
[[ $workers =~ ^[1-9][0-9]*$ ]] || usage "$@"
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
# the upload steps below read.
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# Read in the binaries job, since this container has no Go (e2e/harness-postgres.ts).
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# What the binaries job built, which this leg executes instead of building: run-server.sh
# executes the server by its path, and harness-bus.ts executes the natsd of the chromium-bus leg
# from the directory that holds it. These projects select no row of broker-approval.e2e.ts, so
# this leg starts no run-broker.sh (packages/dispatch/e2e/harness-real-broker.ts).
export DISPATCH_E2E_SERVER_BIN="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker/dispatch"
export DISPATCH_E2E_BROKER_BIN_DIR="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker"
=======
# Read in the binaries job, since this container has no Go (e2e/harness-postgres.ts).
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# What the binaries job built, which this leg executes instead of building: run-server.sh
# executes the server by its path, and harness-bus.ts executes the natsd and the fixturebuckets of
# the chromium-bus leg from the directory that holds them. These projects select no row of
# broker-approval.e2e.ts, so this leg starts no run-broker.sh
# (packages/dispatch/e2e/harness-real-broker.ts).
export DISPATCH_E2E_SERVER_BIN="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker/dispatch"
export DISPATCH_E2E_BROKER_BIN_DIR="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
# The blob report this leg hands the merge job. Its name carries the leg, so the legs'
# reports keep their own names when the merge job downloads them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
# `--project` and `--workers` are the whole selection, and the first of them selects
# this leg's rows and nothing else. Until dispatch://INFRA-1280 it did not: each
# `-alone` project named every parallel project in its `dependencies`, so this command
# carried `--no-deps`, without which Playwright would have run the whole suite here
# before this leg's own rows, and the shard jobs had run it already. Those
# `dependencies` are gone, and that flag with them.
#
# `--workers=1`, the count unless the layout target gives another, says the thing the
# measurement rests on instead of leaning on a default. The configuration's own default is the
# same one worker (the top-level `packages/dispatch/e2e/playwright.config.ts#workers: 1`), so an
# `-alone` leg is green with or without the flag today; what the flag adds is that the leg stays
# one worker wide if that default ever moves. A wider count is refused rather than measured: `packages/dispatch/e2e/main-thread-hold.ts#refuseASharedRun` fails every row that calls `measureDraw` when
# `config.workers` is above one, printing the one-worker command that fixes it. So the
# guard is what makes the reading honest, and this line is what says what an `-alone` leg's run
# is: one project, one row at a time, on a machine with nothing else on it. The layout target's
# rows call no `measureDraw`, so its four workers are no shared reading.
#
# `list` beside `blob`: the blob reporter prints nothing, and this leg's row count is
# read from the list reporter's `Running N tests using M workers` line, which the merge
# job reports against the merged report's own count. No `--shard`: these projects are
# not sharded, so each leg runs its whole project.
#
# `./e2e/failure-reporter.ts` beside them, named here for the reason dispatch-browser-shard-suite.sh
# gives: a `--reporter` on the command line replaces the config's list, so a leg that did not
# name it would record no row and keep its run directory whether it passed or failed.
#
# `junit` beside them where Bazel names the target's test.xml (XML_OUTPUT_FILE), for that reason
# too, with the options dispatch-browser-shard-suite.sh gives: the daily flaky-test reading reads
# the target's cases, each with its project and its failed tries, from that file.
#
# The suite's own status is carried in a file rather than in `$?` or in PIPESTATUS,
# for the reason dispatch-browser-shard-suite.sh gives at length, and its traces under
# e2e/test-results/<target> (`--output`), for the reason that script gives too.
reporters=list,blob,./e2e/failure-reporter.ts
junit_env=()
if [ -n "${XML_OUTPUT_FILE:-}" ]; then
  reporters+=,junit
  junit_env=(PLAYWRIGHT_JUNIT_OUTPUT_FILE="$XML_OUTPUT_FILE" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1)
fi
rm -f "$work/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" env "${junit_env[@]}" bunx playwright test --config e2e/playwright.config.ts --project="$project" --workers="$workers" --output "e2e/test-results/$target" --reporter="$reporters" 2>&1 ||
    echo "$?" > "$work/suite-status"; } | tee "$work/playwright-log.txt"
status=0
[ ! -f "$work/suite-status" ] || status=$(cat "$work/suite-status")
kill "$sampler" 2>/dev/null || true
# The row count this leg printed, for the merge job's first reading. It travels beside
# the blob report, in a directory of its own so that `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/alone-$project.txt"
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this step still
# ends on the suite's own status.
"$root/.github/scripts/dispatch-browser-samples.sh" report "$record" "$project"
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
