#!/usr/bin/env bash
# One `-alone` leg of the Dispatch browser suite, or its layout leg: the Playwright run of one
# unsharded project, the row count the merge job reads, and the memory and CPU sampler this leg
# starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-alone-suite.sh <project> [<workers>]
#
# <project> is this leg's Playwright project: one of the three `-alone` ones or `chromium-bus`, the
# one //packages/dispatch:e2e_<project> names, or the layout target's `chromium-layout`. It is the
# `--project` the run takes, and it names the blob report this leg writes, the row count file
# beside it and the title of the sampler's readings.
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
# Each stack's Postgres starts from the PostgreSQL 18 tree the target declares: its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). The browsers are the browser
# image's, under the PLAYWRIGHT_BROWSERS_PATH the target inherits from the container.
#
# Everything it keeps is under the target's undeclared outputs ($TEST_UNDECLARED_OUTPUTS_DIR),
# which Bazel keeps with the result, a test-browser leg keeps in its bazel-bep artifact and the
# nightly's alone and layout jobs restore before its uploads (.github/scripts/dispatch-browser-alone-outputs.sh):
#   blob-report/report-alone-<project>.zip  the blob report the merge job merges
#   rows/alone-<project>.txt                the row count the merge job reads against it
#   playwright-report.json                  the run's JSON report, every try of every row
#   record/                                 the sampler's readings and the stack's server logs
#   test-results/                           the traces of the rows that failed
# What it writes beside them goes under a short directory of its own under /tmp, which it removes
# when it exits.
#
# e2e/own-network.sh runs the Playwright run in a network namespace of its own, with a veth beside
# its loopback: the target's sandbox has a loopback alone, where Chromium reads navigator.onLine as
# false, which changes how a page recovers from a failed script download
# (web/src/features/shell/DeploymentResilience.tsx). The script's header says what else it avoids.
# The stack's Postgres is reached on its Unix socket, which the namespace does not change.
#
# Run from packages/dispatch, as the target runs it (bazel/bun/runner.sh, directory
# packages/dispatch), with the built-input variables set:
#   ../../.github/scripts/dispatch-browser-alone-suite.sh webkit-alone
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
: "${PGBIN:?dispatch-browser-alone-suite.sh starts the stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
report=${TEST_UNDECLARED_OUTPUTS_DIR:?the suite writes its report under TEST_UNDECLARED_OUTPUTS_DIR, which Bazel sets}

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
# A short directory of the target's own under /tmp, not $TEST_TMPDIR: each stack's Postgres serves
# on a unix socket in the run directory, whose path holds at most 107 bytes
# (e2e/harness-postgres.ts's socketPathLimit), and $TEST_TMPDIR's path alone can pass that, as
# in a test job's container (172 bytes for the template's socket at e9e95219). A directory, not
# a link, since the harness resolves its paths; it goes when this script exits, after the record
# below is kept.
work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
record=$work/dispatch-e2e-record
# $work holds what the run writes beside its outputs, the run directory the stack pool makes
# (mkdtempSync in os.tmpdir(), in e2e/harness-pool.ts's startPool) among it, from which the record
# below collects the stack's logs.
export TMPDIR="$work"
mkdir -p "$report/rows" "$record"
# The sampler, started as a background process of this script's own shell and killed by
# the trap below, as the shard job starts and kills it. It writes memory-samples.txt
# and cpu-samples.txt into the directory it is given, which the record below is, and
# the reading at the end of this script takes them from there.
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true; rm -rf -- "$work"' EXIT
export DISPATCH_E2E_PG_BIN=$PGBIN
echo "dispatch-browser-alone-suite: the stack's Postgres starts from $DISPATCH_E2E_PG_BIN" >&2
# The blob report this leg hands the merge job. Its name carries the leg, so the legs'
# reports keep their own names when the merge job downloads them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
# The JSON report, at the name and place tools/bazelci/cmd/bazel-cache/playwright.go reads a
# browser target's report from, the name e2e/playwright.config.ts gives the one it writes when
# no `--reporter` replaces its list.
export PLAYWRIGHT_JSON_OUTPUT_FILE="$report/playwright-report.json"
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
# not sharded, so each leg runs its whole project. `json` beside them: the JSON report the
# config's own list writes, which this command's list replaces.
#
# `./e2e/failure-reporter.ts` beside them, named here for the reason dispatch-browser-shard-suite.sh
# gives: a `--reporter` on the command line replaces the config's list, so a leg that did not
# name it would record no row and keep its run directory whether it passed or failed.
#
# The suite's own status is carried in a file rather than in `$?` or in PIPESTATUS,
# for the reason dispatch-browser-shard-suite.sh gives at length, and its traces under
# the outputs' test-results/ (`--output`), for the reason that script gives too.
#
# Playwright runs through `bun x`, the pinned Bun the runner puts first on PATH, over the install
# the target declares (@bun_checkout//:store, which the runner lays out): never a `bunx` of the
# machine's.
rm -f "$work/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" e2e/own-network.sh bun x playwright test --config e2e/playwright.config.ts --project="$project" --workers="$workers" --output "$report/test-results" --reporter=list,blob,json,./e2e/failure-reporter.ts 2>&1 ||
    echo "$?" > "$work/suite-status"; } | tee "$work/playwright-log.txt"
status=0
[ ! -f "$work/suite-status" ] || status=$(cat "$work/suite-status")
kill "$sampler" 2>/dev/null || true
# The row count this leg printed, for the merge job's first reading. It travels beside
# the blob report, in a directory of its own so that `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/alone-$project.txt"
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this script still
# ends on the suite's own status.
"$root/.github/scripts/dispatch-browser-samples.sh" report "$record" "$project"
# What the run left behind, collected into the record, which is kept beside the report. Neither
# changes how the leg ends.
"$root/.github/scripts/dispatch-browser-alone-record.sh" "$work" ||
  echo "dispatch-browser-alone-suite: the record of what the run left behind is incomplete"
cp -R "$record" "$report/record" ||
  echo "dispatch-browser-alone-suite: could not keep the record beside the report"
exit "$status"
