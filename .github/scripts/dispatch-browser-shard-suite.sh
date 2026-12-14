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
# is the root the Playwright config path below is read from.
#
# It reads two variables the runner sets for every step: $RUNNER_TEMP, under which this leg's
# reports, record and run directory are written, and $GITHUB_WORKSPACE, the checkout the sampler
# and the stacks' binaries are read from.
#
# Run from packages/dispatch, with $RUNNER_TEMP and $GITHUB_WORKSPACE set:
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

# $RUNNER_TEMP holds everything this step writes, the run directory the stack pool
# makes (mkdtempSync in os.tmpdir(), in e2e/harness-pool.ts's startPool) among it, which is what
# the upload steps below read. TMPDIR is exported on the command line, not in this
# step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget gives.
export TMPDIR="$RUNNER_TEMP"
# The stacks' logs stay after a green run as well as a red one (e2e/global-teardown.ts), so the
# record step after this one keeps each stack's postgres.log, which holds every reset's own lines
# (e2e/seed.ts) and the plan of any slow statement of one, whatever the leg did.
export DISPATCH_E2E_KEEP_LOGS=1
# A references run follows the pull-request run in one job, which left its output here, uploaded
# already (the header says what), so the lane clears it before it writes any of its own.
if [ "$lane" = references ]; then
  rm -rf "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP"/dispatch-e2e-run-* e2e/test-results
fi
# This record and the leg report the blob script writes each have one directory, because only
# the first line of a multi-line upload path is translated into this container's filesystem.
mkdir -p "$RUNNER_TEMP/dispatch-e2e-record"
# The sampler, started as a background process of this step's own shell and killed by
# the trap below, as the alone job starts and kills it. It writes memory-samples.txt
# and cpu-samples.txt into the directory it is given, which the record below is, and
# the reading at the end of this step takes them from there.
"$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
trap 'kill "$sampler" 2>/dev/null || true' EXIT
# This image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's
# binaries provider: initdb and pg_ctl live in that directory alone, and a job inside a
# container has no docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
# Read in the binaries job, since this container has no Go (e2e/harness-postgres.ts).
export DISPATCH_E2E_PG_CONNECTIONS=$connections
# What the binaries job built, which run-server.sh, run-signin-issuer.sh and run-broker.sh
# execute instead of building: the server and the sign-in issuer by their paths, the broker's
# three by the directory that holds them.
export DISPATCH_E2E_SERVER_BIN="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker/dispatch"
export DISPATCH_E2E_ISSUER_BIN="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker/dev-oidc-issuer"
export DISPATCH_E2E_BROKER_BIN_DIR="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker"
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
# `--add-reporter=blob` keeps the configured list, failure and shard reporters.
# The list reporter prints the count the merge job checks, the failure reporter tells
# teardown whether to keep logs, and the shard reporter places rows by measured time
# rather than count (e2e/shard-split.ts).
# The project, grep and file selections are left unquoted on purpose, to split into words.
status=0
NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
  bash "$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-record-blob.sh" "$RUNNER_TEMP" "shard-$shard" "" \
  bunx playwright test --config e2e/playwright.config.ts $projects $lane_grep $lane_files --shard=$shard/$legs --workers 4 \
  --add-reporter=blob || status=$?
kill "$sampler" 2>/dev/null || true
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this step still
# ends on the suite's own status.
title="shard $shard"
[ "$lane" != references ] || title="shard $shard references"
"$GITHUB_WORKSPACE/.github/scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "$title"
exit "$status"
