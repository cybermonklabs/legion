#!/usr/bin/env bash
# One shard leg of the Dispatch browser suite: the stacks' binaries, the lane's projects, the
# Playwright run over this leg's share of their row time, the row count the merge job reads,
# and the memory and CPU sampler this leg starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-shard-suite.sh <shard> <lane> <connections> <legs>
#
# <shard> is this leg's number out of the job's legs, the shard job's `${{ matrix.shard }}`: it
# is the `--shard` numerator below, and it names the blob report this leg writes, the row count
# file beside it and the title of the sampler's readings. <lane> is the run's lane: the
# workflow's own `lane` input where it is `pull-request` or `full`, and `references` for the
# reference rows, which the pull-request lane's legs run after their own rows in a run of their
# own (the targets `e2e_references_shard_<n>`). It decides which projects run, whether the run is
# held to the `@pr` rows and whether it is held to the references lane's spec files, and an
# unknown one ends this script below. A references run follows the pull-request run in one job,
# which left its reports, record, stacks' run directories and traces where this run writes its own
# and uploaded them already: this run removes them first, before anything of its own is written.
# <connections> is the connection limit each stack's Postgres must allow, which the binaries job
# reads and hands on as `${{ needs.binaries.outputs.connections }}`, because this job's container
# has no Go to compute it with; it becomes DISPATCH_E2E_PG_CONNECTIONS below.
# <legs> is how many legs the shard job runs, its `${{ strategy.job-total }}`: the `--shard`
# denominator below. The job's matrix is the one place the count is written, and this argument
# is how it reaches Playwright
# (.github/ci-notes/dispatch-browser.md#where-the-leg-count-is-written-and-how-it-was-chosen).
#
# All four are arguments rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives.
#
# The step keeps its own `timeout-minutes` and its working directory, packages/dispatch, which
# is the root the Playwright config path and the reporter path below are read from.
#
# Where it writes depends on whether $RUNNER_TEMP reaches it. dispatch-browser.yaml's shard job
# passes it (--test_env=RUNNER_TEMP), and its later steps read what this leg wrote there: the
# reports under $RUNNER_TEMP/leg-report, named after the shard alone (report-shard-<n>.zip,
# shard-<n>.txt and the row lists e2e/shard-reporter.ts writes), the record under
# $RUNNER_TEMP/dispatch-e2e-record, the stacks' run directory, this step's status and log. A target
# RUNNER_TEMP does not reach, as a test job of ci.yaml runs it beside other targets on one machine,
# writes everything under a short directory of its own under /tmp instead and its report (the
# blob report, the row count and the row lists) under $TEST_UNDECLARED_OUTPUTS_DIR, which the
# leg keeps with the target's log; there every name carries the lane as well
# (report-<lane>-shard-<n>.zip, <lane>-shard-<n>.txt, <lane>-shard-<n>.*.jsonl), the file store's
# bucket is the target's own
# (dispatch-e2e-files-<lane>-shard-<n>, which each stack suffixes with its worker), the references
# lane clears nothing, and the record is collected at the end
# (.github/scripts/dispatch-browser-shard-record.sh <dir>) and kept beside the report. Either way
# Playwright writes under e2e/test-results/<target> (--output), and the sampler and the stacks'
# binaries are read from the checkout this script is in.
#
# Run from packages/dispatch:
#   ../../.github/scripts/dispatch-browser-shard-suite.sh 1 full 100 6
# CI runs it in dispatch-browser.yaml's shard job, at the step "Browser-test dispatch dashboard
# (shard ${{ matrix.shard }} of ${{ strategy.job-total }})".
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-shard-suite.sh takes this leg's shard number, the run's" \
    "lane, the stacks' connection limit and the job's leg count:" \
    ".github/scripts/dispatch-browser-shard-suite.sh" \
    "<shard> <pull-request|full|references> <connections> <legs>. It was given: $*"
  exit 1
}

[ "$#" -eq 4 ] || usage "$@"
shard=$1
lane=$2
connections=$3
legs=$4
[[ "$legs" =~ ^[1-9][0-9]*$ ]] || {
  echo "::error::<legs> is the shard job's leg count, \${{ strategy.job-total }}, a positive" \
    "whole number, not '$legs'"
  exit 1
}

# The leg's target, whose output directory Playwright writes under, and the leg's name in its
# report's files.
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
target="e2e_${lane//-/_}_shard_$shard"
if [ -n "${RUNNER_TEMP:-}" ]; then
  work=$RUNNER_TEMP
  report=$RUNNER_TEMP/leg-report
  leg="shard-$shard"
else
  # A short directory of the target's own under /tmp, not $TEST_TMPDIR: each stack's Postgres serves
  # on a unix socket in the run directory, whose path holds at most 107 bytes
  # (e2e/harness-postgres.ts's socketPathLimit), and $TEST_TMPDIR's path alone can pass that, as
  # in a test job's container (172 bytes for the template's socket at e9e95219). A directory, not
  # a link, since the harness resolves its paths; it goes when this script exits, after the record
  # below is kept.
  work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
  report=${TEST_UNDECLARED_OUTPUTS_DIR:?the suite writes its report under TEST_UNDECLARED_OUTPUTS_DIR, which Bazel sets, unless RUNNER_TEMP reaches it}
  leg="$lane-shard-$shard"
  export DISPATCH_E2E_FILE_STORE_BUCKET="dispatch-e2e-files-$leg"
fi
record=$work/dispatch-e2e-record
# $work holds everything this step writes, the run directory the stack pool
# makes (mkdtempSync in os.tmpdir(), in e2e/harness-pool.ts's startPool) among it, which is what
# the upload steps below read. TMPDIR is exported on the command line, not in this
# step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget gives.
export TMPDIR="$work"
# The stacks' logs stay after a green run as well as a red one (e2e/global-teardown.ts), so the
# record step after this one keeps each stack's postgres.log, which holds every reset's own lines
# (e2e/seed.ts) and the plan of any slow statement of one, whatever the leg did.
export DISPATCH_E2E_KEEP_LOGS=1
# A references run follows the pull-request run in one job, which left its output in $RUNNER_TEMP,
# uploaded already (the header says what), so the lane clears it before it writes any of its own.
# A target with directories of its own has nothing of another run to clear.
if [ "$lane" = references ] && [ -n "${RUNNER_TEMP:-}" ]; then
  rm -rf "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP"/dispatch-e2e-run-* e2e/test-results
fi
# The two directories this step's output is sorted into, each of them one artifact
# below: the leg's report, which the merge job reads, and the record of what the run
# left behind. One directory per artifact because only the first line of a multi-line
# `path:` is translated into the container's own filesystem - the step below says what
# that cost when it was not done.
mkdir -p "$report/rows" "$record"
# The sampler, started as a background process of this step's own shell and killed by
# the trap below, as the alone job starts and kills it. It writes memory-samples.txt
# and cpu-samples.txt into the directory it is given, which the record below is, and
# the reading at the end of this step takes them from there.
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true; [ -n "${RUNNER_TEMP:-}" ] || rm -rf -- "$work"' EXIT
# This image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's
# binaries provider: initdb and pg_ctl live in that directory alone, and a job inside a
# container has no docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
# Read in the binaries job, since this container has no Go (e2e/harness-postgres.ts).
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# What the binaries job built, which run-server.sh, run-signin-issuer.sh and run-broker.sh
# execute instead of building: the server and the sign-in issuer by their paths, the broker's
# three by the directory that holds them.
export DISPATCH_E2E_SERVER_BIN="$root/packages/envoy/out/dispatch-e2e-broker/dispatch"
export DISPATCH_E2E_ISSUER_BIN="$root/packages/envoy/out/dispatch-e2e-broker/dev-oidc-issuer"
export DISPATCH_E2E_BROKER_BIN_DIR="$root/packages/envoy/out/dispatch-e2e-broker"
# The blob report this leg hands the merge job. Its name carries the leg, so the legs'
# reports keep their own names when the merge job downloads them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
# Where e2e/shard-reporter.ts writes this leg's two row lists, <leg>.selection.jsonl and
# <leg>.ran.jsonl (DISPATCH_E2E_LEG_NAME): the rows/ directory the upload carries beside the blob
# report, as it carries the row count written below. The merge job's reading one holds the legs'
# lists against each other (packages/dispatch/e2e/tools/leg-rows.ts), which is what sees a row of
# the selection that no leg ran or that two ran; the row count cannot, since it counts only what
# the legs ran.
export DISPATCH_E2E_LEG_ROWS_DIR="$report/rows"
export DISPATCH_E2E_LEG_NAME="$leg"
# The lane's projects, named rather than left to the config, and the one place each
# lane's list is written. An unknown lane ends the step here rather than running the
# default set under a name nobody meant, and this is the one place that refuses it now
# that no install step reads the lane for engines.
#
# `stub`, `stub-phone` and `stub-layout` are in the pull-request and full lanes: a stubbed
# row is a row of this suite like any other, and it runs here rather than in a leg of its own
# so that neither the leg capture of the merge job's readings nor its row accounting has
# to learn a new name.
# They start no harness of their own either - this run starts one stack per worker
# already, for the real-stack rows beside them - and the config starts their static
# file server itself, for a run that names one of them (`packages/dispatch/e2e/playwright.config.ts#webServer`).
# `stub-layout` holds the layout rows and caps them at one worker (`workers: 1` in that
# config), so a leg runs its layout rows one at a time while its other three workers run
# the leg's other rows: four layout rows at once on this leg's four workers read past
# the time a layout reading is given (`layoutRowTimeoutMs`, packages/dispatch/e2e/layout-check.ts).
#
# `--grep '@pr'` on the pull-request lane alone is what holds that lane to the rows a
# pull request is answered by: every stubbed row carries the tag, and so do the
# real-stack rows of the journeys that must be seen on a pull request. Playwright
# applies a command-line grep **on top of** a project's own, never in place of it -
# measured at this branch's base, 475d7609, where `iphone` listed 109 rows and 4 of
# them under `--grep '@pr'`, and `webkit` 40 rows and 7 of them, and again at this
# head, 23f2d137, where `iphone` listed 119 and the same 4, and `webkit` 40 and the
# same 7 - so the two tagged projects keep their own axis and the command's grep
# selects the rows that carry both tags.
# Every row without the tag runs on the full lane, which `ci.yaml` runs for every
# merge group and the nightly runs daily, so `main` is gated exactly as it was and what
# a displaced row loses is feedback on the pull request itself
# (dispatch://INFRA-1407, departure 1). `e2e/__tests__/pull-request-lane.test.ts` holds
# the lane to its budget by listing the config with this same grep.
case "$lane" in
  pull-request)
    projects="--project=chromium --project=iphone --project=stub --project=stub-phone --project=stub-layout"
    # Anchored as `tagged("pr")` is (e2e/configurations.ts), which is what
    # e2e/__tests__/pull-request-lane.test.ts lists this lane with: a bare `@pr`
    # would also take a row titled `@prototype`, and the two readings of this lane
    # must select the same rows or the budget test measures another lane.
    lane_grep="--grep=(^|\\s)@pr(\\s|$)"
    lane_files=""
    ;;
  full)
    projects="--project=chromium --project=iphone --project=webkit --project=webkit-iphone
    --project=firefox --project=firefox-download-navigation --project=chromium-plain-http
    --project=chromium-plain-http-sign-out --project=stub --project=stub-phone
    --project=stub-layout"
    lane_grep=""
    lane_files=""
    ;;
  references)
    # The eleven spec files the reference framework's Verification document names, the
    # nine of the reading list's walk (e2e/reading-rows.ts), and main's parse-count walk,
    # which holds every page those rows draw to no parse of a stored text on the page's
    # own thread, and the one place they are written: dispatch-browser.yaml's shard job runs
    # them after the pull-request rows, on the legs of a pull request whose run does not run the
    # full lane, whose `chromium` project holds every one of them, so that document's
    # checks read CI at the head rather than a run of an hour and a half by hand. Every
    # Chromium row of them, `@pr` or not, so no grep. Each is a Playwright file
    # filter, a regular expression matched against a spec's absolute path, and each
    # matches the one file of that name under e2e/ and no other. The rows' targets name the same
    # data as every lane's (packages/dispatch's :e2e_data), so a file added to this list needs no
    # entry anywhere else to be read by them, and surface-lists.test.ts holds the list's files to
    # the sources the covered writing boxes draw. A reading spec this list does not name runs on
    # no pull request, so the walk's gate reads this arm the same way and
    # fails naming it (packages/dispatch/e2e/__tests__/reading-walk.test.ts).
    projects="--project=chromium"
    lane_grep=""
    lane_files="e2e/bare-references.e2e.ts e2e/btw.e2e.ts e2e/mention-composer.e2e.ts
    e2e/mention-reference.e2e.ts e2e/reference-kinds.e2e.ts e2e/reference-naming.e2e.ts
    e2e/reference-picker.e2e.ts e2e/reference-titles.e2e.ts e2e/refetch-budget.e2e.ts
    e2e/writing-surfaces.e2e.ts e2e/search.e2e.ts
    e2e/reading-agents.e2e.ts e2e/reading-answers.e2e.ts e2e/reading-broadcasts.e2e.ts
    e2e/reading-conversation.e2e.ts e2e/reading-documents.e2e.ts e2e/reading-inbox-asks.e2e.ts
    e2e/reading-inbox-threads.e2e.ts e2e/reading-pages.e2e.ts e2e/reading-references.e2e.ts
    e2e/parse-count.e2e.ts"
    ;;
  *)
    echo "::error::lane must be pull-request, full or references, not '$lane'"
    exit 1
    ;;
esac
# Why the projects are named at all: a shard splits the rows of every project the run
# selects, so a project this leg does not name is a project it would spread over the
# job's machines. `visual` and `visual-phone` are in the default selection, and their
# image comparisons belong to the `visual` job, which runs them one row at a time, so
# naming the projects above is what keeps them off these machines. The three `-alone`
# projects stay out because this list does not name them, and for no other reason:
# `filterProjects` reads `default` only where the command line named no project
# (`projects.filter((project) => includeNonDefault || project.default)` at
# Playwright 1.64.1's runner, lib/runner/index.js in its package, under its
# `if (!projectNames)`), and every lane above names its own: five in
# the pull-request lane, eleven in the full one and one in the references one. The
# `default: false` each `-alone` project carries (the three entries of
# `packages/dispatch/e2e/playwright.config.ts#aloneProjects`) is what keeps them out of a run
# that names no project, which this is not. The alone job names them, one machine each.
#
# `list` beside `blob`: the blob reporter prints nothing, and this leg's row count is
# read from the list reporter's `Running N tests using M workers` line, which the merge
# job reports against the merged report's own count. $projects and $lane_files are left
# unquoted on purpose, to split into words.
#
# `./e2e/failure-reporter.ts` beside them, and it has to be named HERE: a `--reporter`
# on the command line REPLACES the config's reporter list rather than adding to it
# (e2e/run-outcome.ts cites the line), so without it this leg would load none of the
# config's own reporters, nothing would record how its rows ended, and the teardown
# would keep the run directory of every leg, green ones included. A path is read as a
# reporter module relative to the working directory below, which is this package's
# root (lib/cli/testActions.js:204-211).
#
# `./e2e/shard-reporter.ts` beside them, named here for the same reason: it is what makes
# `--shard=$shard/$legs` this leg's share of the lane's row TIME rather than Playwright's share
# of its row count. Each leg places every row of every project the lane selects by the row times
# that main's full-lane runs, and each run that `--run <id>` named, measured
# (e2e/shard-weights.json) - a row on its own, or with the rows Playwright must run in order beside
# it - and keeps its own; e2e/shard-split.ts says why the count split left one leg a fifth heavier
# than the others, why a split by file came to do the same, and how every leg computes one
# placement. Without it here the legs would split by count again, every row still run once, and
# nothing red. It prints one line to the log before the first row: this leg's rows, the row time
# it expects of this leg and of the run, and how many of its rows it placed by an estimate.
#
# The suite's own status is carried in a file, not in `$?` and not in `${PIPESTATUS[0]}`:
# the run is piped into `tee`, and without the `||` a failing suite would end this script
# at once under `set -e` and pipefail, before the row count and the sampler's readings
# below are written. The `||` writes the status and lets the pipeline succeed. Each side
# of a pipeline is its own subshell, so a variable set in the left-hand one does not
# survive it, which is why the status goes into a file; the script exits on it at the end.
#
# `--output` keeps this run's traces and screenshots under e2e/test-results/<target>: a run
# empties its output directory when it starts, so a run that shared e2e/test-results with
# another target's would delete what that one left.
rm -f "$work/suite-status"
{ NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" bunx playwright test --config e2e/playwright.config.ts $projects $lane_grep $lane_files --shard=$shard/$legs --workers 4 \
    --output "e2e/test-results/$target" \
    --reporter=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts 2>&1 ||
    echo "$?" > "$work/suite-status"; } | tee "$work/playwright-log.txt"
status=0
[ ! -f "$work/suite-status" ] || status=$(cat "$work/suite-status")
kill "$sampler" 2>/dev/null || true
# The row count this leg printed, for the merge job's first reading. It travels beside
# the blob report, in a directory of its own so that `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/$leg.txt"
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this step still
# ends on the suite's own status.
title="shard $shard"
[ "$lane" != references ] || title="shard $shard references"
"$root/.github/scripts/dispatch-browser-samples.sh" report "$record" "$title"
# A target with directories of its own collects what its run left behind itself, as the shard
# job's step after this one does, and keeps the record beside its report. Neither changes how
# the leg ends.
if [ -z "${RUNNER_TEMP:-}" ]; then
  "$root/.github/scripts/dispatch-browser-shard-record.sh" "$work" ||
    echo "dispatch-browser-shard-suite: the record of what the run left behind is incomplete"
  cp -R "$record" "$report/record" ||
    echo "dispatch-browser-shard-suite: could not keep the record beside the report"
fi
exit "$status"
