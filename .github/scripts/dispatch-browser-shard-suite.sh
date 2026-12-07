#!/usr/bin/env bash
# One shard leg of the Dispatch browser suite: the file store its stacks write uploads to, the
# lane's projects, the Playwright run over this leg's share of their row time, its reports, and
# the memory and CPU sampler this leg starts and reads back.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-shard-suite.sh <shard> <lane> <connections> <legs>
#
# The targets //packages/dispatch:e2e_full_shard_<shard> run it, through
# .github/scripts/dispatch-browser-target.sh --in-image, which placed the binaries, the dashboard
# and the contracts' dist in the checkout and runs this in the browser image, from
# packages/dispatch: the root the Playwright config path and the reporter paths below are read
# from.
#
# <shard> is this leg's number out of the lane's legs: it is the `--shard` numerator below, and it
# names the blob report this leg writes, the row count file beside it and the title of the
# sampler's readings. <lane> is `full`, the lane ci.yaml's shards and the nightly run, and the
# one lane with targets. The `pull-request` and `references` arms below have none, since the full
# lane holds every one of their rows (the plan of dispatch://INFRA-7803, departure 6), and stay as
# the lists packages/dispatch/web/src/__tests__/reference-lane.ts reads. The lane decides which
# projects run, whether the run is held to the `@pr` rows and whether it is held to the
# references lane's spec files, and an unknown one ends this script below. <connections> is the
# connection limit each stack's Postgres must allow, the configuration's fixed
# DISPATCH_E2E_PG_CONNECTIONS, which dispatch-browser-target.sh held to the store's own count.
# <legs> is how many legs the lane has, the `--shard` denominator below, written once in
# packages/dispatch/BUILD.bazel (_SHARDS)
# (.github/ci-notes/dispatch-browser.md#where-the-leg-count-is-written-and-how-it-was-chosen).
#
# It writes its reports where Bazel keeps them, under $TEST_UNDECLARED_OUTPUTS_DIR, which the
# shard job keeps as test.outputs/ of the target: the blob report (blob-report/), which ci.yaml's
# browser-report job merges, the JSON report (playwright-report.json, which
# dispatch-browser-target.sh names), the rows it selected and ran (rows/), its record (record/)
# and the traces of its failed rows (test-results/). The scripts it calls (the file store's wait
# and check, the record) read and write under $RUNNER_TEMP, as they did in a job's step: here
# that is the test's own $TEST_TMPDIR.
#
# It fails where its blob report holds results for more or fewer rows than the count its run
# printed, as well as where its Playwright run or the file store's check fails; a failed run keeps
# its own status.
#
# Run from packages/dispatch under bazel test, through dispatch-browser-target.sh:
#   bazel test --config=ci <the flags of .github/ci/configurations.json's x86-64-browser-full> \
#     //packages/dispatch:e2e_full_shard_1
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

root=$(cd "$(dirname "$0")/../.." && pwd)
out=$TEST_UNDECLARED_OUTPUTS_DIR
export RUNNER_TEMP=$TEST_TMPDIR
# The stacks' logs stay after a green run as well as a red one (e2e/global-teardown.ts), so the
# record below keeps each stack's postgres.log, which holds every reset's own lines (e2e/seed.ts)
# and the plan of any slow statement of one, whatever the leg did.
export DISPATCH_E2E_KEEP_LOGS=1
mkdir -p "$out/rows" "$RUNNER_TEMP/dispatch-e2e-record"
# The file store every stack PUTs its bucket in and writes the uploaded files to, the image's own
# weed, started here and stopped by the trap below; why its flags are these is
# .github/ci-notes/dispatch-browser.md#the-file-store-the-shard-job-starts-and-the-flags-it-needs.
# Its address and bucket are the configuration's DISPATCH_E2E_FILE_STORE_ENDPOINT and
# DISPATCH_E2E_FILE_STORE_BUCKET, the port and the bucket the wait script reads.
mkdir -p "$RUNNER_TEMP/weed"
weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 -s3.port=18333 \
  -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
  -master.raftHashicorp -master.raftBootstrap \
  > "$RUNNER_TEMP/weed.log" 2>&1 &
weed=$!
trap 'kill "$weed" 2>/dev/null || true' EXIT
# Three minutes hold the port wait's 120 s and the 24 s the wait takes once the store answers
# (.github/ci-notes/dispatch-browser.md#why-the-stores-readiness-wait-writes-reads-and-deletes-an-object).
(cd "$root" && timeout 180 .github/scripts/dispatch-browser-wait-for-store.sh)
# The sampler, started as a background process of this shell and killed by the trap below, as the
# alone leg starts and kills it. It writes memory-samples.txt and cpu-samples.txt into the
# directory it is given, which the record below is, and the reading at the end takes them from
# there.
"$root/.github/scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
trap 'kill "$sampler" "$weed" 2>/dev/null || true' EXIT
# The image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's binaries
# provider: initdb and pg_ctl live in that directory alone, and a leg inside the image has no
# docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# The blob report this leg hands browser-report. Its name carries the leg, so the legs' reports
# keep their own names when browser-report gathers them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-shard-$shard.zip"
# Where e2e/shard-reporter.ts writes this leg's two row lists, shard-<N>.selection.jsonl and
# shard-<N>.ran.jsonl, beside the row count written below: what a reader of one leg opens to see
# which rows it was given and which it ran.
export DISPATCH_E2E_LEG_ROWS_DIR="$out/rows"
# The lane's projects, named rather than left to the config, and the one place each
# lane's list is written. An unknown lane ends the step here rather than running the
# default set under a name nobody meant, and this is the one place that refuses it now
# that no install step reads the lane for engines.
#
# `stub` and `stub-phone` are in the pull-request and full lanes: a stubbed row is a
# row of this suite like any other, and it runs here rather than in a leg of its own so
# that neither the leg capture of the merge job's readings nor its row accounting has
# to learn a new name.
# They start no harness of their own either - this run starts one stack per worker
# already, for the real-stack rows beside them - and the config starts their static
# file server itself, for a run that names one of them (`packages/dispatch/e2e/playwright.config.ts#webServer`).
#
# `--grep '@pr'` on the pull-request lane alone is what holds that lane to the rows a
# pull request is answered by: every stubbed row carries the tag, and so do the
# real-stack rows of the journeys that must be seen on a pull request. Playwright
# applies a command-line grep **on top of** a project's own, never in place of it -
# measured at this branch's base, 475d7609, where `iphone` listed 109 rows and 4 of
# them under `--grep '@pr'`, and `webkit` 40 rows and 7 of them, and again at this
# head, 23f2d137, where `iphone` listed 119 and the same 4, and `webkit` 40 and the
# same 7 - so the two tagged projects keep their own axis and the command's grep
# selects the rows that carry both tags (dispatch://INFRA-1407, departure 1).
# No target runs the pull-request lane: every row, with the tag or without it, runs on
# the full lane, which every run of `ci.yaml` requests and the nightly runs daily.
# `e2e/__tests__/pull-request-lane.test.ts` holds the lane to its budget by listing the
# config with this same grep.
case "$lane" in
  pull-request)
    projects="--project=chromium --project=iphone --project=stub --project=stub-phone"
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
    --project=chromium-plain-http-sign-out --project=stub --project=stub-phone"
    lane_grep=""
    lane_files=""
    ;;
  references)
    # The eleven spec files the reference framework's Verification document names, the
    # nine of the reading list's walk (e2e/reading-rows.ts), and main's parse-count walk,
    # which holds every page those rows draw to no parse of a stored text on the page's
    # own thread, and the one place they are written. No target runs this arm (the plan of
    # dispatch://INFRA-7803, departure 6): the full lane's `chromium` project holds every one
    # of them, and every run requests the full lane's legs, so that document's checks read CI
    # at the head rather than a run of an hour and a half by hand. Every Chromium row of them,
    # `@pr` or not, so no grep.
    # Each is a Playwright file filter, a regular expression matched against a spec's
    # absolute path, and each matches the one file of that name under e2e/ and no other. The
    # full lane's legs hold packages/dispatch's :e2e_data, so a file added to this list needs no
    # entry anywhere else to be read by them, and surface-lists.test.ts holds the list's files to
    # the sources the covered writing boxes draw. The walk's gate reads this arm the same way
    # and fails naming a reading spec it does not name
    # (packages/dispatch/e2e/__tests__/reading-walk.test.ts).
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
# `if (!projectNames)`), and every lane above names its own: four in
# the pull-request lane, ten in the full one and one in the references one. The
# `default: false` each `-alone` project carries (the three entries of
# `packages/dispatch/e2e/playwright.config.ts#aloneProjects`) is what keeps them out of a run
# that names no project, which this is not. The alone targets name them, one at a time.
#
# `list` beside `blob`: the blob reporter prints nothing, and this leg's row count is
# read from the list reporter's `Running N tests using M workers` line. `json` beside them: the
# report that playwright-report.json holds, in which a row that failed and passed on its retry
# shows as one, where Bazel records the leg's pass. $projects and $lane_files are left unquoted on
# purpose, to split into words.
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
# survive it, which is why the status goes into a file; the script exits on it at the end,
# or on the row check below where the run passed.
rm -f "$RUNNER_TEMP/suite-status"
{ bunx playwright test --config e2e/playwright.config.ts $projects $lane_grep $lane_files --shard=$shard/$legs --workers 4 \
    --reporter=list,blob,json,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts --output "$out/test-results" 2>&1 ||
    echo "$?" > "$RUNNER_TEMP/suite-status"; } | tee "$RUNNER_TEMP/playwright-log.txt"
status=0
[ ! -f "$RUNNER_TEMP/suite-status" ] || status=$(cat "$RUNNER_TEMP/suite-status")
kill "$sampler" 2>/dev/null || true
# The row count this leg printed, in a directory of its own beside the blob report, so that
# `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$RUNNER_TEMP/playwright-log.txt" |
  tail -n 1 > "$out/rows/shard-$shard.txt"
# The rows of the blob report, held to that count: a row is a test that has an `onTestEnd` event
# in the zip's report.jsonl, Playwright's own event stream, counted once by its testId whatever
# its outcome, so a retried row is one row and a skipped or failed row is a row. The leg fails
# where the two differ, where the blob report is missing or cannot be read, and where the run
# printed no count, and the one line it prints is the proof test.log keeps
# (.github/ci-notes/dispatch-browser.md#why-a-shard-or-alone-leg-counts-the-rows-of-its-blob-report).
# unzip and jq are the browser image's.
blob=$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME
count=$out/rows/shard-$shard.txt
printed=$(cat "$count")
reported=$(unzip -p "$blob" report.jsonl |
  jq -n '[inputs | select(.method == "onTestEnd") | .params.test.testId] | unique | length') || reported=
rows_status=1
if [ -z "$reported" ]; then
  echo "::error::rows: $blob is missing or cannot be read; $count holds ${printed:-no count}"
elif [ -z "$printed" ]; then
  echo "::error::rows: $blob holds results for $reported rows; $count holds no count, since the run printed no 'Running N tests' line"
elif [ "$reported" -ne "$printed" ]; then
  echo "::error::rows: $blob holds results for $reported rows; $count holds $printed, the count the run printed; they differ"
else
  echo "rows: $blob holds results for $reported rows; $count holds $printed, the count the run printed"
  rows_status=0
fi
# The sampler's two readings, titled with this leg so a run's notices say which leg each is from,
# then what the run left behind, kept under the leg's record. After the suite and before the exit
# below, so a failed run or a failed row check still keeps them.
title="shard $shard"
[ "$lane" != references ] || title="shard $shard references"
"$root/.github/scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "$title"
"$root/.github/scripts/dispatch-browser-shard-record.sh"
cp -R "$RUNNER_TEMP/dispatch-e2e-record" "$out/record"
# After the run: a write the stacks made that grew the store's collection fails the leg
# (.github/ci-notes/dispatch-browser.md#why-the-file-store-is-checked-again-after-the-browser-step).
(cd "$root" && timeout 120 packages/envoy/internal/tests3/one-collection.sh check dispatch-e2e-objects "$RUNNER_TEMP/weed.log")
# A failed run ends the leg on its own status, so the row check never turns it green; a run that
# passed ends it on the row check's.
[ "$status" -ne 0 ] || status=$rows_status
exit "$status"
