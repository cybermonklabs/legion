#!/usr/bin/env bash
# One shard leg of the Dispatch browser suite: its own file store and private runtime,
# readiness and no-growth checks, the lane's projects with four Playwright workers,
# and the reports, sampler readings and diagnostics cached in Bazel's test outputs.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-shard-suite.sh <shard> <lane> <legs>
#   .github/scripts/dispatch-browser-shard-suite.sh --target <id> <lane> <stub|real> \
#     [--web-dist <rlocationpath>] -- <spec>...
# Target mode uses Bazel's shard index/count. Stub targets resolve the web build directly.
#
#
# <shard> is this leg's number out of the job's legs, the shard job's `${{ matrix.shard }}`: it
# is the `--shard` numerator below, and it names the blob report this leg writes, the row count
# file beside it and the title of the sampler's readings. <lane> is `pull-request` or `full`;
# it decides which projects run and whether the run is held to the `@pr` rows.
# An unknown lane ends the script. Each execution starts its own file store and uses a fresh
# temporary directory.
# <legs> is how many legs the shard job runs, its `${{ strategy.job-total }}`: the `--shard`
# denominator below. The job's matrix is the one place the count is written, and this argument
# is how it reaches Playwright
# (.github/ci-notes/dispatch-browser.md#where-the-leg-count-is-written-and-how-it-was-chosen).
#
# All three are arguments rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives.
#
# The Bazel target sets the working directory to packages/dispatch, the root the Playwright
# config and reporter paths below are read from. The workflow bounds the target's execution.
#
# It reads $RUNNER_TEMP as the parent of its private runtime directory and $GITHUB_WORKSPACE
# as the checkout holding the sampler. Reports and diagnostic records leave through
# $TEST_UNDECLARED_OUTPUTS_DIR, not through the caller's temporary directory. What Bazel built for
# the leg, the web dist, the stacks' binaries, the connections each stack's Postgres must allow and
# on the full lane the historical web dist, reaches it in the variables
# .github/scripts/dispatch-browser-built-inputs.sh exports, which the target's command runs first.
#
# Run from packages/dispatch, with $RUNNER_TEMP, $GITHUB_WORKSPACE, $TEST_UNDECLARED_OUTPUTS_DIR and
# those variables set:
#   ../../.github/scripts/dispatch-browser-shard-suite.sh 1 full 6
# CI runs it in dispatch-browser.yaml's shard job, at the step "Browser-test dispatch dashboard
# (shard ${{ matrix.shard }} of ${{ strategy.job-total }})".
set -euo pipefail

usage() {
  echo "::error::usage: <shard> <pull-request|full> <legs>, or" \
    "--target <id> <pull-request|full> <stub|real>" \
    "[--web-dist <runfile>] -- <spec>...; given: $*" >&2
  exit 1
}

target_mode=0
stack=real
specs=()
if [ "${1:-}" = --target ]; then
  [ "$#" -ge 6 ] || usage "$@"
  target_mode=1
  group=$2
  lane=$3
  stack=$4
  shift 4
  [[ $group =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] || usage "$@"
  case $lane in pull-request | full) ;; *) usage "$@" ;; esac
  case $stack in stub | real) ;; *) usage "$@" ;; esac
  if [ "$stack" = stub ]; then
    [ "${1:-}" = --web-dist ] && [ "$#" -ge 3 ] || usage "$@"
    runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
    [ -n "$runfiles" ] && [ -d "$runfiles/$2" ] || {
      echo "::error::no web dist runfile $2 under ${runfiles:-<unset>}" >&2
      exit 1
    }
    export DISPATCH_E2E_WEB_DIST="$runfiles/$2"
    shift 2
  fi
  [ "${1:-}" = -- ] && [ "$#" -ge 2 ] || usage "$@"
  shift
  input_specs=("$@")
  export DISPATCH_E2E_GROUP_BROKER=0
  for spec in "$@"; do
    [ -f "$spec" ] || { echo "::error::target spec does not exist: $spec" >&2; exit 1; }
    [ "$spec" != e2e/broker-approval.e2e.ts ] || export DISPATCH_E2E_GROUP_BROKER=1
    # Playwright treats positional paths as regular expressions against absolute paths.
    # Escape metacharacters and anchor the suffix so a neighboring spec cannot match.
    escaped=$(printf '%s' "$spec" | sed 's/[][(){}.^$*+?|\\]/\\&/g')
    specs+=("(^|/)$escaped\$")
  done
  legs=${TEST_TOTAL_SHARDS:-1}
  index=${TEST_SHARD_INDEX:-0}
  [[ $legs =~ ^[1-9][0-9]*$ && $index =~ ^(0|[1-9][0-9]*)$ ]] &&
    [ "$index" -lt "$legs" ] || { echo "::error::invalid Bazel shard index/count: $index/$legs" >&2; exit 1; }
  shard=$((index + 1))
  [ -z "${TEST_SHARD_STATUS_FILE:-}" ] || : > "$TEST_SHARD_STATUS_FILE"
  identity="target-$group-shard-$shard"
else
  [ "$#" -eq 3 ] || usage "$@"
  shard=$1
  lane=$2
  legs=$3
  identity="shard-$shard"
fi
[[ "$legs" =~ ^[1-9][0-9]*$ ]] || {
  echo "::error::<legs> is the shard job's leg count, \${{ strategy.job-total }}, a positive" \
    "whole number, not '$legs'"
  exit 1
}

if [ "$stack" = real ]; then
  [ "$lane" != full ] ||
    : "${DISPATCH_E2E_LEGACY_WEB_DIST:?the full lane reads the historical dashboard: run the target command, which starts with dispatch-browser-built-inputs.sh --legacy-web-build}"
  : "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"
fi
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the cached outputs directory}
# Keep socket paths short enough for the harness's Postgres Unix sockets. The runner's
# temporary directory is short; Bazel's TEST_TMPDIR can exceed the socket path limit.
export RUNNER_TEMP
RUNNER_TEMP=$(mktemp -d "$RUNNER_TEMP/browser.XXXXXX")
export TMPDIR="$RUNNER_TEMP"
export DISPATCH_E2E_KEEP_LOGS=1
scripts="$GITHUB_WORKSPACE/.github/scripts"
collection="$GITHUB_WORKSPACE/packages/envoy/internal/tests3/one-collection.sh"
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$GITHUB_WORKSPACE/scripts/e2e/lib/process-tree.sh"
sampler=
store=
readiness=
browser=
reporter=

# A signal can arrive before setsid creates the owned group. In that case signal its
# direct child, too, and track both identities until the grace period ends before reaping.
stop_owned_group() {
  local pid=$1 signal=$2 grace=$3 label=$4 deadline
  kill -"$signal" -- "-$pid" 2>/dev/null || kill -"$signal" "$pid" 2>/dev/null || true
  deadline=$((SECONDS + grace))
  while { kill -0 -- "-$pid" 2>/dev/null || kill -0 "$pid" 2>/dev/null; } &&
    [ "$SECONDS" -lt "$deadline" ]; do sleep 0.1; done
  if kill -0 -- "-$pid" 2>/dev/null || kill -0 "$pid" 2>/dev/null; then
    echo "::warning::the target's $label did not stop within $grace s; killing its owned processes"
  fi
  kill -KILL -- "-$pid" 2>/dev/null || true
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

# Bun and Playwright must receive INT rather than inherit the ignore of a shell's & job.
# Keep the process group until all its descendants stop, even when the runner exits first.
stop_browser() {
  [ -n "$browser" ] || return 0
  stop_owned_group "$browser" INT 30 browser
  browser=
}

# Check the same live store after every suite outcome, then stop it before collecting its
# complete log. An earlier failure keeps its status even when a cleanup also fails.
finish() {
  local status=$? cleanup_status=0 check_status=0
  trap - EXIT
  trap '' HUP INT TERM
  set +e
  if [ -n "$readiness" ]; then
    # one-collection.sh's nested timeouts lead groups of their own. Freeze the direct
    # child before walking its children, so those groups cannot escape by reparenting.
    stop_tree "$readiness" || cleanup_status=$?
    wait "$readiness" 2>/dev/null
  fi
  stop_browser
  if [ -n "$reporter" ]; then
    kill "$reporter" 2>/dev/null
    wait "$reporter" 2>/dev/null
  fi
  if [ -n "$sampler" ]; then
    stop_owned_group "$sampler" TERM 5 sampler
  fi
  if [ -f "$RUNNER_TEMP/file-store-prepared" ]; then
    if [ -z "$(proc_start "$store")" ]; then
      echo "::error::the target's file store stopped during the browser run"
      cleanup_status=1
    fi
    timeout --kill-after=5s 120s "$collection" check dispatch-e2e-objects "$RUNNER_TEMP/weed.log" ||
      check_status=$?
    echo "file-store no-growth check: dispatch-e2e-objects exit $check_status"
    [ "$check_status" -eq 0 ] || cleanup_status=$check_status
    printf 'collection=dispatch-e2e-objects\nstatus=%s\n' "$check_status" \
      > "$RUNNER_TEMP/dispatch-e2e-record/file-store-check.txt" || cleanup_status=$?
  fi
  if [ -n "$store" ]; then
    # The store is this target's own and goes with its runtime, and the no-growth check above
    # has already read it, so it gets no graceful stop: SeaweedFS 3.97's waits 10 s for a master
    # to drop its volumes (-volume.preStopSeconds), then up to 30 s more for each connection to
    # the volume server that carries no request (httpdown's StopTimeout; the connection's idle
    # deadline), and the store's own filer and S3 gateway leave such connections. The weed.log
    # line "graceful stop cluster http server" is where such a stop waits.
    kill -KILL "$store" 2>/dev/null
    wait "$store" 2>/dev/null
  fi
  "$scripts/dispatch-browser-shard-record.sh" || cleanup_status=$?
  if [ -f "$RUNNER_TEMP/playwright-log.txt" ]; then
    cp "$RUNNER_TEMP/playwright-log.txt" "$RUNNER_TEMP/dispatch-e2e-record/" || cleanup_status=$?
  fi
  if [ "$target_mode" -eq 1 ]; then
    for list in selection ran; do
      if [ -f "$RUNNER_TEMP/leg-report/rows/shard-$shard.$list.jsonl" ]; then
        mv "$RUNNER_TEMP/leg-report/rows/shard-$shard.$list.jsonl" \
          "$RUNNER_TEMP/leg-report/rows/$identity.$list.jsonl" || cleanup_status=$?
      fi
    done
  fi
  mv "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$outputs/" || cleanup_status=$?
  if [ -d "$RUNNER_TEMP/test-results" ]; then
    mv "$RUNNER_TEMP/test-results" "$outputs/" || cleanup_status=$?
  fi
  if [ "$cleanup_status" -eq 0 ]; then
    rm -rf "$RUNNER_TEMP" || cleanup_status=$?
  else
    echo "::error::target cleanup failed; remaining diagnostics are in $RUNNER_TEMP"
  fi
  [ "$status" -ne 0 ] || status=$cleanup_status
  exit "$status"
}
trap finish EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$RUNNER_TEMP/leg-report/rows" "$RUNNER_TEMP/dispatch-e2e-record" "$outputs"
setsid "$scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
# This image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's
# binaries provider: initdb and pg_ctl live in that directory alone, and a job inside a
# container has no docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
# The blob report this leg hands the merge job. Its name carries the leg, so the legs'
# reports keep their own names when the merge job downloads them into one directory.
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$RUNNER_TEMP/leg-report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$identity.zip"
# Where e2e/shard-reporter.ts writes this leg's two row lists, shard-<N>.selection.jsonl and
# shard-<N>.ran.jsonl: the rows/ directory the upload carries beside the blob report, as it
# carries the row count written below. The merge job's reading one holds the legs' lists
# against each other (packages/dispatch/e2e/tools/leg-rows.ts), which is what sees a row of the
# selection that no leg ran or that two ran; the row count cannot, since it counts only what the
# legs ran.
export DISPATCH_E2E_LEG_ROWS_DIR="$RUNNER_TEMP/leg-report/rows"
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
    ;;
  full)
    projects="--project=chromium --project=iphone --project=webkit --project=webkit-iphone
    --project=firefox --project=firefox-download-navigation --project=chromium-plain-http
    --project=chromium-plain-http-sign-out --project=stub --project=stub-phone
    --project=stub-layout"
    lane_grep=""
    ;;
  *)
    echo "::error::lane must be pull-request or full, not '$lane'"
    exit 1
    ;;
esac
if [ "$target_mode" -eq 1 ]; then
  if [ "$stack" = stub ]; then
    projects="--project=stub --project=stub-phone --project=stub-layout"
  elif [ "$lane" = pull-request ]; then
    projects="--project=chromium --project=iphone"
  elif [ "$lane" = full ]; then
    projects="--project=chromium --project=iphone --project=webkit --project=webkit-iphone
    --project=firefox --project=firefox-download-navigation --project=chromium-plain-http
    --project=chromium-plain-http-sign-out"
  fi
fi
store_ports=(-s3.port=18333)
if [ "$target_mode" -eq 1 ]; then
  ports=$(python3 "$GITHUB_WORKSPACE/packages/dispatch/e2e/dispatch-browser-ports.py")
  read -r master master_grpc filer filer_grpc volume volume_grpc s3 s3_grpc stub extra <<< "$ports"
  for port in "$master" "$master_grpc" "$filer" "$filer_grpc" "$volume" "$volume_grpc" "$s3" "$s3_grpc" "$stub"; do
    [[ $port =~ ^[1-9][0-9]*$ ]] || { echo "::error::port allocator returned invalid ports: $ports" >&2; exit 1; }
  done
  [ -z "${extra:-}" ] || { echo "::error::port allocator returned extra values: $ports" >&2; exit 1; }
  export SEAWEED_MASTER_PORT=$master SEAWEED_MASTER_GRPC_PORT=$master_grpc
  export SEAWEED_FILER_PORT=$filer SEAWEED_FILER_GRPC_PORT=$filer_grpc
  export DISPATCH_E2E_STUB_PORT=$stub
  store_ports=(-master.port="$master" -master.port.grpc="$master_grpc"
    -filer.port="$filer" -filer.port.grpc="$filer_grpc"
    -volume.port="$volume" -volume.port.grpc="$volume_grpc"
    -s3.port="$s3" -s3.port.grpc="$s3_grpc")
fi


if [ "$stack" = real ]; then

# The file store belongs to this target, never to an earlier workflow step or another lane.
# Keep the image's volume flags and the single-node Raft flags used by the browser job.
export DISPATCH_E2E_FILE_STORE_ENDPOINT="http://127.0.0.1:${s3:-18333}"
export DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files
mkdir -p "$RUNNER_TEMP/weed"
weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 "${store_ports[@]}" \
  -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
  -master.raftHashicorp -master.raftBootstrap > "$RUNNER_TEMP/weed.log" 2>&1 &
store=$!
# A live proof reads this one owned process, never a scan for a matching command.
# The archived copy is diagnostic only: cached output must never be used to signal a PID.
# weed.pid holds one line: "PID START_TICKS", or "PID gone" if the store already exited.
store_start=$(proc_start "$store")
printf '%s %s\n' "$store" "${store_start:-gone}" > "$RUNNER_TEMP/weed.pid.tmp"
mv -f "$RUNNER_TEMP/weed.pid.tmp" "$RUNNER_TEMP/weed.pid"
ready_status=0
# Readiness runs in a session of its own: stopping its tree at the deadline freezes and kills
# only that session's processes, never a member of this wrapper's own process group.
(cd "$GITHUB_WORKSPACE" && exec setsid "$scripts/dispatch-browser-wait-for-store.sh" "$store") &
readiness=$!
ready_deadline=$((SECONDS + 180))
while [ -n "$(proc_start "$readiness")" ] && [ "$SECONDS" -lt "$ready_deadline" ]; do sleep 0.1; done
if [ -n "$(proc_start "$readiness")" ]; then
  ready_status=124
  stop_tree "$readiness" || true
  wait "$readiness" 2>/dev/null || true
else
  wait "$readiness" || ready_status=$?
fi
readiness=
if [ "$ready_status" -ne 0 ]; then
  echo "::error::the target's file-store readiness failed (exit $ready_status; 124 is the 180 s bound)"
  cat "$RUNNER_TEMP/weed.log"
  exit "$ready_status"
fi
fi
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
# the pull-request lane and eleven in the full one. The
# `default: false` each `-alone` project carries (the three entries of
# `packages/dispatch/e2e/playwright.config.ts#aloneProjects`) is what keeps them out of a run
# that names no project, which this is not. The alone job names them, one machine each.
#
# `list` beside `blob`: the blob reporter prints nothing, and this leg's row count is
# read from the list reporter's `Running N tests using M workers` line, which the merge
# job reports against the merged report's own count. $projects and $lane_grep are left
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
# Keep the browser in its own session so a signal to this wrapper can stop its whole
# process tree. The FIFO keeps tee's status separate without losing the suite's status.
mkfifo "$RUNNER_TEMP/playwright.pipe"
tee "$RUNNER_TEMP/playwright-log.txt" < "$RUNNER_TEMP/playwright.pipe" &
reporter=$!
# Project arguments have no whitespace; a file argument may have it.
read -r -a project_args <<< "${projects//$'\n'/ }"
grep_args=()
[ -z "$lane_grep" ] || grep_args=("$lane_grep")
empty_args=()
if [ "$target_mode" -eq 1 ] && [ "$lane" = pull-request ]; then
  empty_args=(--pass-with-no-tests)
fi
NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
  env --default-signal=INT,QUIT setsid bun x playwright test --config e2e/playwright.config.ts "${project_args[@]}" "${grep_args[@]}" "${empty_args[@]}" "${specs[@]}" --shard=$shard/$legs --workers 4 \
  --output "$RUNNER_TEMP/test-results" \
  --reporter=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts > "$RUNNER_TEMP/playwright.pipe" 2>&1 &
browser=$!
status=0
wait "$browser" || status=$?
stop_browser
# The sampler's readings end with the suite: its report below, and the uploaded samples a reader
# takes the same numbers from again, hold no tick of the store's check, its shutdown or the record.
stop_owned_group "$sampler" TERM 5 sampler
sampler=
report_status=0
wait "$reporter" || report_status=$?
reporter=
[ "$status" -ne 0 ] || status=$report_status
# Playwright suppresses its no-tests error whenever --shard is set, even on full runs.
if [ "$target_mode" -eq 1 ] && [ "$lane" != pull-request ] &&
   [ "$status" -eq 0 ] &&
   [ ! -s "$RUNNER_TEMP/leg-report/rows/shard-$shard.selection.jsonl" ]; then
  echo "::error::$identity selected no rows in the $lane lane" >&2
  status=1
fi
if [ "$target_mode" -eq 1 ] && [ "$lane" = full ] && [ "$status" -eq 0 ]; then
  for spec in "${input_specs[@]}"; do
    file=${spec#e2e/}
    if ! jq -e --arg file "$file" 'select(.[1] == $file)' \
      "$RUNNER_TEMP/leg-report/rows/shard-$shard.selection.jsonl" > /dev/null; then
      echo "::error::$identity: $spec selected no full-lane rows" >&2
      status=1
    fi
  done
fi
# The row count this leg printed, for the merge job's first reading. It travels beside
# the blob report, in a directory of its own so that `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$RUNNER_TEMP/playwright-log.txt" |
  tail -n 1 > "$RUNNER_TEMP/leg-report/rows/$identity.txt"
if [ "$target_mode" -eq 1 ] && [ "$lane" = pull-request ] &&
   [ "$status" -eq 0 ] && [ ! -s "$RUNNER_TEMP/leg-report/rows/$identity.txt" ] &&
   [ -f "$RUNNER_TEMP/leg-report/rows/shard-$shard.selection.jsonl" ] &&
   [ ! -s "$RUNNER_TEMP/leg-report/rows/shard-$shard.selection.jsonl" ] &&
   [ -f "$RUNNER_TEMP/leg-report/rows/shard-$shard.ran.jsonl" ] &&
   [ ! -s "$RUNNER_TEMP/leg-report/rows/shard-$shard.ran.jsonl" ]; then
  printf '0\n' > "$RUNNER_TEMP/leg-report/rows/$identity.txt"
fi
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this step still
# ends on the suite's own status.
title="$identity"
"$scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "$title" ||
  { report_status=$?; [ "$status" -ne 0 ] || status=$report_status; }
exit "$status"
