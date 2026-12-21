#!/usr/bin/env bash
# One spec group of the Dispatch browser suite, a target `e2e_<lane>_shard_<n>` of
# packages/dispatch/BUILD.bazel: a real-stack group's own file store and private runtime, its
# readiness and no-growth checks, the group's specs in the lane's projects with four Playwright
# workers, and the reports, sampler readings and diagnostics cached in Bazel's test outputs.
#
#   .github/scripts/dispatch-browser-shard-suite.sh --target <n> <lane> <stub|real> \
#     [--web-dist <rlocationpath>] [--split <k>/<m>] -- <spec>...
#
# <n> is the group's number, its `e2e-shard` tag. The blob report the group writes, its row count
# and row lists, and the title of the sampler's readings are named `<lane>-shard-<n>`, the
# identity ci-ok's browser row accounting (packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts)
# owes each target. <lane> is `pull-request` or `full`: it decides which projects run and whether
# the run is held to the `@pr` rows; an unknown lane ends the script. A stub group serves the web
# build at --web-dist and starts no file store, database or Go server. `--split <k>/<m>` runs the
# k-th of m parts of the group's rows (Playwright's `--shard`), for a group whose rows several
# targets split; a whole group runs as `--shard=1/1`. The specs are the group's files, relative
# to packages/dispatch, and nothing else runs.
#
# The Bazel target sets the working directory to packages/dispatch, the root the Playwright
# config and reporter paths below are read from, and bounds the target's execution.
#
# Each target owns its store and private runtime, on ports the OS picks. Bazel-built inputs reach
# a real-stack group through dispatch-browser-built-inputs.sh, which its command runs first.
# Reports and records are undeclared test outputs: under leg-report/ where the caller set
# RUNNER_TEMP (the nightly), at the top of the outputs where it did not (a leg of ci.yaml).
set -euo pipefail
# The readiness wait below is bash 5.1's `wait -n -p`: refuse an older bash before anything starts.
if ((BASH_VERSINFO[0] < 5 || (BASH_VERSINFO[0] == 5 && BASH_VERSINFO[1] < 1))); then
  echo "::error::dispatch-browser-shard-suite.sh needs bash 5.1 or later (wait -n -p), not $BASH_VERSION"
  exit 1
fi

# The target's body runs as a bash process of its own that this top level only waits for, and the
# signal traps that decide the target's status are here. This top level runs only `wait` and
# builtins, and a trapped signal, or one pending when it starts, ends its `wait` at once
# (wait.def). A shell that runs foreground commands does not act on every signal: while bash 5.2
# waits for a command it holds a SIGINT sent to the shell alone, and drops it when the command is a
# command substitution, for which it keeps no job, or when it lands after bash has recorded the
# command's end (jobs.c: wait_sigint_handler, waitchld); and any trapped signal pending while bash
# parses a command substitution's text again, as it does at each expansion, runs its trap there,
# where the trap's own text can fail to parse, and the signal is lost (eval.c, parse_command). A
# signal here sends the body TERM, which bash acts on once the body's current command ends; the
# body expands no command substitution while its traps are set, but in the 180 s deadline's stop,
# after which it ends anyway. Once the body has cleaned up, the target ends with the signal's
# status, whatever the body's own was. The body starts as a `&` job, so it starts with INT ignored,
# as the readiness and sampler jobs do; a terminal's INT reaches this top level.
if [ -z "${DISPATCH_BROWSER_SHARD_BODY:-}" ]; then
  signal_status=
  body=
  forward() {
    [ -n "$signal_status" ] || signal_status=$1
    [ -z "$body" ] || kill -TERM "$body" 2>/dev/null || :
  }
  trap 'forward 129' HUP
  trap 'forward 130' INT
  trap 'forward 143' TERM
  DISPATCH_BROWSER_SHARD_BODY=1 "$BASH" "${BASH_SOURCE[0]}" "$@" &
  body=$!
  # A signal that came before the body's pid was known.
  [ -z "$signal_status" ] || kill -TERM "$body" 2>/dev/null || :
  body_status=0
  while :; do
    wait -n -p body_ended "$body" && body_status=0 || body_status=$?
    [ -z "${body_ended-}" ] || break
    # A signal cut the wait short, and its trap has sent the body TERM. A body that a signal ended
    # before its own traps were set is a job bash forgets once it has reported its end, which it
    # does as it reads the next line of a trap's text (parse.y, notify_and_cleanup), and `wait -n`
    # then answers "no such job" and names none; so stop once the kernel no longer names this shell
    # the body's parent.
    stat=
    { IFS= read -r -d '' stat <"/proc/$body/stat"; } 2>/dev/null || :
    read -r _ parent _ <<<"${stat##*) }"
    [ "$parent" = "$$" ] || break
  done
  exit "${signal_status:-$body_status}"
fi
unset DISPATCH_BROWSER_SHARD_BODY

usage() {
  echo "::error::usage: --target <n> <pull-request|full> <stub|real>" \
    "[--web-dist <runfile>] [--split <k>/<m>] -- <spec>...; given: $*" >&2
  exit 1
}

[ "${1:-}" = --target ] && [ "$#" -ge 6 ] || usage "$@"
shard=$2
lane=$3
stack=$4
shift 4
[[ $shard =~ ^[1-9][0-9]*$ ]] || usage "$@"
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
# A whole group is one shard of one, as e2e/shard-reporter.ts places rows under --shard.
shard_args=(--shard=1/1)
if [ "${1:-}" = --split ]; then
  [[ ${2:-} =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] && [ "${BASH_REMATCH[1]}" -le "${BASH_REMATCH[2]}" ] ||
    usage "$@"
  shard_args=("--shard=$2")
  shift 2
fi
[ "${1:-}" = -- ] && [ "$#" -ge 2 ] || usage "$@"
shift
input_specs=("$@")
specs=()
export DISPATCH_E2E_GROUP_BROKER=0
for spec in "$@"; do
  [ -f "$spec" ] || { echo "::error::target spec does not exist: $spec" >&2; exit 1; }
  [ "$spec" != e2e/broker-approval.e2e.ts ] || export DISPATCH_E2E_GROUP_BROKER=1
  # Playwright treats positional paths as regular expressions against absolute paths.
  # Escape metacharacters and anchor the suffix so a neighboring spec cannot match.
  escaped=$(printf '%s' "$spec" | sed 's/[][(){}.^$*+?|\\]/\\&/g')
  specs+=("(^|/)$escaped\$")
done

if [ "$stack" = real ]; then
  [ "$lane" != full ] ||
    : "${DISPATCH_E2E_LEGACY_WEB_DIST:?the full lane reads the historical dashboard: run the target command, which starts with dispatch-browser-built-inputs.sh --legacy-web-build}"
  : "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"
fi
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the cached outputs directory}
# Keep socket paths short enough for the harness's Postgres Unix sockets. The runner's
# temporary directory is short; Bazel's TEST_TMPDIR can exceed the socket path limit.
had_runner_temp=0
if [ -n "${RUNNER_TEMP:-}" ]; then
  had_runner_temp=1
  RUNNER_TEMP=$(mktemp -d "$RUNNER_TEMP/browser.XXXXXX")
else
  RUNNER_TEMP=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
fi
export RUNNER_TEMP
work=$RUNNER_TEMP
report=$RUNNER_TEMP/leg-report
leg="$lane-shard-$shard"
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
export GITHUB_WORKSPACE="${GITHUB_WORKSPACE:-$root}"
export TMPDIR="$RUNNER_TEMP"
export DISPATCH_E2E_KEEP_LOGS=1
scripts="$GITHUB_WORKSPACE/.github/scripts"
collection="$GITHUB_WORKSPACE/packages/envoy/internal/tests3/one-collection.sh"
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$GITHUB_WORKSPACE/scripts/e2e/lib/process-tree.sh"
sampler=
store=
readiness=
ready_bound=
browser=
reporter=

# end_child SIGNAL PID signals PID, a child of this shell, and waits for it, only while the kernel
# still names this shell its parent, as it does a child that has exited and is not yet reaped.
# bash 5.2 can lose the exit of a child that ends as a trapped signal interrupts `wait`: waitchld
# (jobs.c) reaps it, then leaves at CHECK_WAIT_INTR before it records the status, and bash holds
# the child running from then on. A bare `wait` on it waits until every other child of this shell
# has ended, and its pid can be another process's by then (packages/envoy/scripts/dev-stack.sh's
# running_child says where that was seen). A signal to this wrapper's process group ends such a
# child as it interrupts the wrapper's wait: the readiness bound, the store and the reporter are in
# that group. The parent is read from /proc/PID/stat in this shell, past the last `) ` since a
# process names itself, and not through a command substitution, which bash would wait for.
end_child() {
  local stat=
  local parent=
  { IFS= read -r -d '' stat <"/proc/$2/stat"; } 2>/dev/null || :
  read -r _ parent _ <<<"${stat##*) }"
  [ "$parent" = "$$" ] || return 0
  kill -"$1" "$2" 2>/dev/null
  wait "$2" 2>/dev/null
}

# start_of PID NAME sets NAME to PID's start (proc_start's answer, field 22 of /proc/PID/stat), or
# to nothing for a process that is gone or a zombie. It reads in this shell, with no command
# substitution, so the body's signal traps never run inside a substitution's parse.
start_of() {
  local stat=
  local -a fields=()
  printf -v "$2" '%s' ''
  { IFS= read -r -d '' stat <"/proc/$1/stat"; } 2>/dev/null || :
  [ -n "$stat" ] || return 0
  read -r -a fields <<<"${stat##*) }"
  [ "${fields[0]}" != Z ] || return 0
  printf -v "$2" '%s' "${fields[19]}"
}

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
  end_child KILL "$pid" || true
}

# Bun and Playwright must receive INT rather than inherit the ignore of a shell's & job.
# Keep the process group until all its descendants stop, even when the runner exits first.
stop_browser() {
  [ -n "$browser" ] || return 0
  stop_owned_group "$browser" INT 30 browser
  browser=
}

# Check the same live store after every suite outcome but a stop signal (below), then stop it before
# collecting its complete log. An earlier failure keeps its status even when a cleanup also fails.
# finish [STATUS] runs once: from the EXIT trap with the exit status, or from on_signal with the
# signal's status, and marks that it has begun before anything else.
#
# After a stop signal the store is not asked anything, and its check reads only its log
# (one-collection.sh check-log). The signal that stops a target, Bazel's at its timeout, goes to the
# whole process group, the store included, and a SeaweedFS that has it drops its volume server
# from its master at once: asked then, the master lists none, and the check printed a file-store
# error for what was the target's own stop (run 50223462540, e2e_full_shard_20, timed out at
# 904 s with its store healthy until the signal).
finishing=
finish() {
  local status=${1:-$?} cleanup_status=0 check_status=0 check_step=check job
  finishing=1
  trap - EXIT
  trap '' HUP INT TERM
  set +e
  if [ -n "$readiness" ]; then
    # one-collection.sh's nested timeouts lead groups of their own. Freeze the direct
    # child before walking its children, so those groups cannot escape by reparenting.
    stop_tree "$readiness" || cleanup_status=$?
    end_child KILL "$readiness"
  fi
  [ -z "$ready_bound" ] || end_child TERM "$ready_bound"
  stop_browser
  [ -z "$reporter" ] || end_child TERM "$reporter"
  if [ -n "$sampler" ]; then
    stop_owned_group "$sampler" TERM 5 sampler
  fi
  if [ -f "$RUNNER_TEMP/file-store-prepared" ]; then
    if [ "$#" -gt 0 ]; then
      check_step=check-log
      echo "file-store no-growth check: a stop signal (exit $status) ended the run and reaches the store too, so the check reads the store's log alone"
    elif [ -z "$(proc_start "$store")" ]; then
      echo "::error::the target's file store stopped during the browser run"
      cleanup_status=1
    fi
    timeout --kill-after=5s 120s "$collection" "$check_step" "$store_collections" "$RUNNER_TEMP/weed.log" ||
      check_status=$?
    echo "file-store no-growth check: $store_collections exit $check_status"
    [ "$check_status" -eq 0 ] || cleanup_status=$check_status
    printf 'collections=%s\nstep=%s\nstatus=%s\n' "$store_collections" "$check_step" "$check_status" \
      > "$RUNNER_TEMP/dispatch-e2e-record/file-store-check.txt" || cleanup_status=$?
  fi
  if [ -n "$store" ]; then
    # The store is this target's own and goes with its runtime, and the no-growth check above
    # has already read it, so it gets no graceful stop: SeaweedFS 3.97's waits 10 s for a master
    # to drop its volumes (-volume.preStopSeconds), then up to 30 s more for each connection to
    # the volume server that carries no request (httpdown's StopTimeout; the connection's idle
    # deadline), and the store's own filer and S3 gateway leave such connections. The weed.log
    # line "graceful stop cluster http server" is where such a stop waits.
    end_child KILL "$store"
  fi
  # Once every named child is stopped, a job whose pid never reached its variable, a signal having
  # come between its `&` and the `$!` after it, is killed too; `jobs -p` in a command substitution
  # lists this shell's jobs, and a stopped and reaped child is no longer this shell's.
  for job in $(jobs -p); do end_child KILL "$job"; done
  "$scripts/dispatch-browser-shard-record.sh" || cleanup_status=$?
  if [ -f "$RUNNER_TEMP/playwright-log.txt" ]; then
    cp "$RUNNER_TEMP/playwright-log.txt" "$RUNNER_TEMP/dispatch-e2e-record/" || cleanup_status=$?
  fi
  # The seconds this group took, from the runner's start to here: its store's start and
  # readiness, the browser run, the store's check and the record. ci-ok's row reader names a group
  # by them when they pass the 600 s a group may take (e2e/tools/dispatch-browser-target-rows.ts):
  # a group grows as specs join it, and its target passes all the same.
  if [ -n "${leg:-}" ] && [ -d "$RUNNER_TEMP/leg-report/rows" ]; then
    printf '%s\n' "$SECONDS" > "$RUNNER_TEMP/leg-report/rows/$leg.seconds" || cleanup_status=$?
  fi
  if [ "$had_runner_temp" = 1 ]; then
    mv "$RUNNER_TEMP/leg-report" "$outputs/" || cleanup_status=$?
  else
    cp -R "$RUNNER_TEMP/leg-report/." "$outputs/" || cleanup_status=$?
  fi
  mv "$RUNNER_TEMP/dispatch-e2e-record" "$outputs/" || cleanup_status=$?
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
# on_signal STATUS runs the cleanup for a stop signal, or, once the cleanup has begun, leaves it to
# finish. It never exits by itself: bash runs a pending trap before it parses each command,
# including the first command of a trap string (eval.c, parse_command), so a handler whose `exit`
# ran inside the EXIT trap would end that trap before its first command, and bash runs no EXIT trap
# again (trap.c, run_exit_trap). A signal that reaches this body as it exits therefore runs the
# cleanup here, and one that reaches it during the cleanup changes nothing. The top level sends
# TERM, and a signal to the whole group reaches this body as well, so each can come twice. The body
# starts with INT ignored (a `&` job), so only HUP and TERM can reach it.
on_signal() {
  trap '' HUP INT TERM
  [ -n "$finishing" ] || finish "$1"
}
trap finish EXIT
trap 'on_signal 129' HUP
trap 'on_signal 143' TERM
mkdir -p "$RUNNER_TEMP/leg-report/rows" "$RUNNER_TEMP/dispatch-e2e-record" "$outputs"
setsid "$scripts/dispatch-browser-samples.sh" sample "$RUNNER_TEMP/dispatch-e2e-record" &
sampler=$!
# This image's own PostgreSQL 18 with pgvector, through e2e/harness-postgres.ts's
# binaries provider: initdb and pg_ctl live in that directory alone, and a job inside a
# container has no docker to run the image provider's digest with.
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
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
# The lane's projects, named rather than left to the config. Each arm below names all of a lane's
# projects, the stub ones among them, and is the one list of them: e2e/__tests__/pull-request-lane.test.ts
# reads the arms (web/src/__tests__/shard-lanes.ts) and holds them to the lane's selection. A group
# runs the part of its lane that is its stack's: the `stub*` projects for a stub group, the others
# for a real-stack group (taken after the `case`). `stub-layout` holds the layout rows and caps
# them at one worker (`workers: 1` in the config): four layout rows at once on four workers read
# past the time a layout reading is given (`layoutRowTimeoutMs`, packages/dispatch/e2e/layout-check.ts).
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
stack_projects=()
for project in ${projects//$'\n'/ }; do
  case "$project" in
    --project=stub*) [ "$stack" = stub ] || continue ;;
    *) [ "$stack" = real ] || continue ;;
  esac
  stack_projects+=("$project")
done
[ "${#stack_projects[@]}" -gt 0 ] || { echo "::error::the $lane lane names no $stack project" >&2; exit 1; }
projects=${stack_projects[*]}
# Read from a file, not a command substitution: this body expands none while its signal traps are
# set (start_of says why).
python3 "$GITHUB_WORKSPACE/packages/dispatch/e2e/dispatch-browser-ports.py" > "$RUNNER_TEMP/ports"
IFS= read -r ports < "$RUNNER_TEMP/ports" || :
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

# The group's Playwright workers (`--workers` below), and so the stacks a real-stack group's
# globalSetup starts, one a worker (e2e/global-setup.ts).
workers=4

if [ "$stack" = real ]; then

# The file store belongs to this target, never to an earlier workflow step or another lane.
# Keep the image's volume flags and the single-node Raft flags used by the browser job.
export DISPATCH_E2E_FILE_STORE_ENDPOINT="http://127.0.0.1:$s3"
export DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files
# The collection the filer writes its own files into, which is no bucket's.
filer_collection=dispatch-e2e-objects
# A bucket for each stack, which readiness makes with the lane bucket, and which each stack takes
# from this list by its index and does not make (e2e/harness-pool.ts's stackBucket).
stack_buckets=
for ((index = 0; index < workers; index++)); do
  stack_buckets+=${stack_buckets:+,}$DISPATCH_E2E_FILE_STORE_BUCKET-worker-$index
done
export DISPATCH_E2E_FILE_STORE_STACK_BUCKETS=$stack_buckets
# Every collection the store's writes go into, one-collection.sh's list, which readiness prepares
# before the first write and finish checks after the last: the filer's own first, then the lane
# bucket, which readiness writes its object into, and the stacks' buckets.
store_collections=$filer_collection,$DISPATCH_E2E_FILE_STORE_BUCKET,$stack_buckets
mkdir -p "$RUNNER_TEMP/weed"
weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 "${store_ports[@]}" \
  -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
  -master.raftHashicorp -master.raftBootstrap -filer.collection="$filer_collection" \
  > "$RUNNER_TEMP/weed.log" 2>&1 &
store=$!
# A live proof reads this one owned process, never a scan for a matching command.
# The archived copy is diagnostic only: cached output must never be used to signal a PID.
# weed.pid holds one line: "PID START_TICKS", or "PID gone" if the store already exited.
start_of "$store" store_start
printf '%s %s\n' "$store" "${store_start:-gone}" > "$RUNNER_TEMP/weed.pid.tmp"
mv -f "$RUNNER_TEMP/weed.pid.tmp" "$RUNNER_TEMP/weed.pid"
ready_status=0
# Readiness runs in a session of its own: stopping its tree at the deadline freezes and kills
# only that session's processes, never a member of this wrapper's own process group.
#
# Readiness or a 180 s bound process, whichever ends first, in `wait -n -p`: a trapped signal, or a
# trap pending when it starts, ends that wait at once (wait.def), and with the bound a process of
# its own no clock is read in a loop of foreground commands.
#
# The launch and the wait are one compound command, which bash reads whole before it runs any of
# it: as it reads each next line of a script it forgets a background job that a signal has ended
# (jobs.c, notify_of_job_status), and `wait -n` would then wait for the bound alone.
{
  (cd "$GITHUB_WORKSPACE" && exec setsid "$scripts/dispatch-browser-wait-for-store.sh" "$store" "$store_collections") &
  readiness=$!
  sleep 180 &
  ready_bound=$!
  wait -n -p ready_ended "$readiness" "$ready_bound" || ready_status=$?
}
# `wait -p` unsets ready_ended first and sets it only for a child that ended (wait.def); after a
# signal it stays unset, and finish stops readiness.
if [ "${ready_ended-}" = "$ready_bound" ]; then
  ready_status=124
  stop_tree "$readiness" || true
  end_child KILL "$readiness" || true
  readiness=
elif [ "${ready_ended-}" = "$readiness" ]; then
  readiness=
fi
# A bound that ended has been reaped, so end_child leaves its pid alone; one that runs is stopped.
end_child TERM "$ready_bound" || true
ready_bound=
if [ "$ready_status" -ne 0 ]; then
  echo "::error::the target's file-store readiness failed (exit $ready_status; 124 is the 180 s bound)"
  cat "$RUNNER_TEMP/weed.log"
  exit "$ready_status"
fi
fi
# Why the projects are named at all: `visual` and `visual-phone` are in the default selection, and
# their image comparisons belong to the `visual` target, which runs them one row at a time; the
# three `-alone` projects carry `default: false` (`packages/dispatch/e2e/playwright.config.ts#aloneProjects`),
# which keeps them out only of a run that names no project (`filterProjects` reads `default` only
# where the command line named none: `projects.filter((project) => includeNonDefault ||
# project.default)` at Playwright 1.64.1's runner, lib/runner/index.js in its package, under its
# `if (!projectNames)`). Naming the group's projects keeps all of them off this target.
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
# `./e2e/shard-reporter.ts` beside them, named here for the same reason: it writes the group's two
# row lists (DISPATCH_E2E_LEG_ROWS_DIR and DISPATCH_E2E_LEG_NAME above), and under `--shard` it
# places the rows by the row times main's full-lane runs measured (e2e/shard-weights.json;
# e2e/shard-split.ts says how every part computes one placement) rather than by count, so the
# parts of a split group share its rows by time. It prints one line to the log before the first
# row: this part's rows, the row time it expects of this part and of the group, and how many of
# its rows it placed by an estimate.
#
# `junit` beside them where Bazel names the target's test.xml (XML_OUTPUT_FILE), for the same
# reason: the configuration's junit reporter never loads under this command line. Its options are
# Playwright's environment variables for the junit reporter (lib/runner/index.js of 1.64.1):
# the file, each case's project in its name, and each failed try before the last. The daily
# flaky-test reading (tools/bazelci/results) reads the target's cases from that file.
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
if [ "$lane" = pull-request ]; then
  empty_args=(--pass-with-no-tests)
fi
reporters=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts
junit_env=()
if [ -n "${XML_OUTPUT_FILE:-}" ]; then
  reporters+=,junit
  junit_env=(PLAYWRIGHT_JUNIT_OUTPUT_FILE="$XML_OUTPUT_FILE" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1)
fi
NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
  env --default-signal=INT,QUIT "${junit_env[@]}" setsid bun x playwright test --config e2e/playwright.config.ts "${project_args[@]}" "${grep_args[@]}" "${empty_args[@]}" "${specs[@]}" "${shard_args[@]}" --workers "$workers" \
  --output "$RUNNER_TEMP/test-results" \
  --reporter="$reporters" > "$RUNNER_TEMP/playwright.pipe" 2>&1 &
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
# A full-lane group must select rows: Playwright passes an empty selection under --shard.
if [ "$lane" != pull-request ] &&
   [ "$status" -eq 0 ] &&
   [ ! -s "$report/rows/$leg.selection.jsonl" ]; then
  echo "::error::$leg selected no rows in the $lane lane" >&2
  status=1
fi
if [ "$lane" = full ] && [ "$status" -eq 0 ]; then
  for spec in "${input_specs[@]}"; do
    file=${spec#e2e/}
    if ! jq -e --arg file "$file" 'select(.[1] == $file)' \
      "$report/rows/$leg.selection.jsonl" > /dev/null; then
      echo "::error::$leg: $spec selected no full-lane rows" >&2
      status=1
    fi
  done
fi
# The row count this leg printed, for the merge job's first reading. It travels beside
# the blob report, in a directory of its own so that `merge-reports` sees zips alone.
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/$leg.txt"
# A pull-request group whose specs hold no @pr row ran nothing, and says so: Playwright prints no
# "Running" line then, and the reporter wrote both lists empty.
if [ "$lane" = pull-request ] &&
   [ "$status" -eq 0 ] && [ ! -s "$report/rows/$leg.txt" ] &&
   [ -f "$report/rows/$leg.selection.jsonl" ] && [ ! -s "$report/rows/$leg.selection.jsonl" ] &&
   [ -f "$report/rows/$leg.ran.jsonl" ] && [ ! -s "$report/rows/$leg.ran.jsonl" ]; then
  printf '0\n' > "$report/rows/$leg.txt"
fi
# The sampler's two readings, titled with this leg so a run's notices say which
# machine each is from. After the suite and before the exit below, so this step still
# ends on the suite's own status.
title="$leg"
"$scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "$title" ||
  { report_status=$?; [ "$status" -ne 0 ] || status=$report_status; }
exit "$status"
