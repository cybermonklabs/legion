#!/usr/bin/env bash


set -euo pipefail
if ((BASH_VERSINFO[0] < 5 || (BASH_VERSINFO[0] == 5 && BASH_VERSINFO[1] < 1))); then
  echo "::error::dispatch-browser-shard-suite.sh needs bash 5.1 or later (wait -n -p), not $BASH_VERSION"
  exit 1
fi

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
  [ -z "$signal_status" ] || kill -TERM "$body" 2>/dev/null || :
  body_status=0
  while :; do
    wait -n -p body_ended "$body" && body_status=0 || body_status=$?
    [ -z "${body_ended-}" ] || break
    stat=
    { IFS= read -r -d '' stat <"/proc/$body/stat"; } 2>/dev/null || :
    read -r _ parent _ <<<"${stat##*) }"
    [ "$parent" = "$$" ] || break
  done
  exit "${signal_status:-$body_status}"
fi
unset DISPATCH_BROWSER_SHARD_BODY

usage() {
  echo "::error::usage: --target <n> <stub|real>" \
    "[--web-dist <runfile>] [--import-closure <runfile>] [--split <k>/<m>] -- <spec>...; given: $*" >&2
  exit 1
}

[ "${1:-}" = --target ] && [ "$#" -ge 5 ] || usage "$@"
shard=$2
stack=$3
shift 3
[[ $shard =~ ^[1-9][0-9]*$ ]] || usage "$@"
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
closure=
if [ "${1:-}" = --import-closure ]; then
  [ "$stack" = real ] && [ "$#" -ge 3 ] || usage "$@"
  runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
  closure="$runfiles/$2/packages/dispatch"
  [ -n "$runfiles" ] && [ -f "$closure/e2e/playwright.config.ts" ] || {
    echo "::error::the browser import closure $2 is missing its Playwright config" >&2
    exit 1
  }
  shift 2
fi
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
  escaped=$(printf '%s' "$spec" | sed 's/[][(){}.^$*+?|\\]/\\&/g')
  specs+=("(^|/)$escaped\$")
done

needs_file_store=no
if [ "$stack" = real ]; then
  file_store_fixture=e2e/file-store-test.ts
  if [ -n "$closure" ]; then
    if [ -f "$closure/$file_store_fixture" ]; then
      needs_file_store=yes
    fi
  else
    needs_file_store=$(bun e2e/browser-imports.ts --contains "$file_store_fixture" "${input_specs[@]}")
  fi
  case "$needs_file_store" in
    yes | no) ;;
    *) echo "::error::invalid file-store fixture result: $needs_file_store" >&2; exit 1 ;;
  esac
  printf 'Browser shard %s imports the file-store fixture: %s\n' "$shard" "$needs_file_store"
  if [ "$needs_file_store" = no ]; then
    unset DISPATCH_E2E_FILE_STORE_ENDPOINT DISPATCH_E2E_FILE_STORE_BUCKET DISPATCH_E2E_FILE_STORE_STACK_BUCKETS
  fi
fi

if [ "$stack" = real ]; then
  : "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"
fi
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the cached outputs directory}
had_runner_temp=0
if [ -n "${RUNNER_TEMP:-}" ]; then
  had_runner_temp=1
  RUNNER_TEMP=$(mktemp -d "$RUNNER_TEMP/browser.XXXXXX")
else
  RUNNER_TEMP=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-e2e.XXXXXX")
fi
export RUNNER_TEMP
work=$RUNNER_TEMP
report=$RUNNER_TEMP/leg-report
leg="full-shard-$shard"
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd -P)
export GITHUB_WORKSPACE="${GITHUB_WORKSPACE:-$root}"
export TMPDIR="$RUNNER_TEMP"
export DISPATCH_E2E_KEEP_LOGS=1
scripts="$GITHUB_WORKSPACE/packages/dispatch/e2e/tools"
collection="$GITHUB_WORKSPACE/packages/envoy/internal/tests3/one-collection.sh"
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$GITHUB_WORKSPACE/scripts/e2e/lib/process-tree.sh"
sampler=
store=
readiness=
ready_bound=
browser=
reporter=
port_keeper=

end_child() {
  local stat=
  local parent=
  { IFS= read -r -d '' stat <"/proc/$2/stat"; } 2>/dev/null || :
  read -r _ parent _ <<<"${stat##*) }"
  [ "$parent" = "$$" ] || return 0
  kill -"$1" "$2" 2>/dev/null
  wait "$2" 2>/dev/null
}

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

stop_browser() {
  [ -n "$browser" ] || return 0
  stop_owned_group "$browser" INT 30 browser
  browser=
}

finishing=
finish() {
  local status=${1:-$?} cleanup_status=0 check_status=0 check_step=check job
  finishing=1
  trap - EXIT
  trap '' HUP INT TERM
  set +e
  if [ -n "$readiness" ]; then
    stop_tree "$readiness" || cleanup_status=$?
    end_child KILL "$readiness"
  fi
  [ -z "$ready_bound" ] || end_child TERM "$ready_bound"
  stop_browser
  [ -z "$reporter" ] || end_child TERM "$reporter"
  if [ -n "$sampler" ]; then
    stop_owned_group "$sampler" TERM 5 sampler
  fi
  for denied in "$RUNNER_TEMP"/file-store-guard/*.denied; do
    [ -f "$denied" ] || continue
    printf '::error::Browser shard %s: %s\n' "$shard" "$(cat "$denied")"
    cleanup_status=1
  done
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
    end_child KILL "$store"
  fi
  [ -z "$port_keeper" ] || end_child TERM "$port_keeper"
  for job in $(jobs -p); do end_child KILL "$job"; done
  "$scripts/dispatch-browser-shard-record.sh" || cleanup_status=$?
  if [ -f "$RUNNER_TEMP/playwright-log.txt" ]; then
    cp "$RUNNER_TEMP/playwright-log.txt" "$RUNNER_TEMP/dispatch-e2e-record/" || cleanup_status=$?
  fi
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
if [[ "$stack" == real ]]; then
  : "${DISPATCH_E2E_PG_BIN:?Set the PostgreSQL 18 bin directory or run the Bazel shard target.}"
  DISPATCH_E2E_FILE_STORE_GUARD_DIR="$RUNNER_TEMP/file-store-guard"
  export DISPATCH_E2E_FILE_STORE_GUARD_DIR
  mkdir -p "$DISPATCH_E2E_FILE_STORE_GUARD_DIR"
fi
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$report/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-$leg.zip"
export DISPATCH_E2E_LEG_ROWS_DIR="$report/rows"
export DISPATCH_E2E_LEG_NAME="$leg"
projects="--project=chromium --project=iphone --project=webkit --project=webkit-iphone
  --project=firefox --project=firefox-download-navigation --project=chromium-plain-http
  --project=chromium-plain-http-sign-out --project=stub --project=stub-phone"
stack_projects=()
for project in ${projects//$'\n'/ }; do
  case "$project" in
    --project=stub*) [ "$stack" = stub ] || continue ;;
    *) [ "$stack" = real ] || continue ;;
  esac
  stack_projects+=("$project")
done
[ "${#stack_projects[@]}" -gt 0 ] || { echo "::error::the full lane names no $stack project" >&2; exit 1; }
projects=${stack_projects[*]}
coproc BROWSER_PORTS { exec python3 "$GITHUB_WORKSPACE/packages/dispatch/e2e/dispatch-browser-ports.py"; }
port_keeper=${BROWSER_PORTS_PID:-}
port_fd=${BROWSER_PORTS[0]:-}
if [ -z "$port_keeper" ] || [ -z "$port_fd" ] ||
  ! IFS= read -r ports <&"$port_fd"; then
  echo "::error::the target's loopback port keeper did not publish its ports" >&2
  exit 1
fi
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

workers=${DISPATCH_E2E_CPU_BUDGET:-}
[[ $workers =~ ^[1-9][0-9]*$ ]] || {
  echo "::error::DISPATCH_E2E_CPU_BUDGET must give the target's CPU reservation, its worker count, not '$workers'" >&2
  exit 2
}

if [ "$needs_file_store" = yes ]; then

export DISPATCH_E2E_FILE_STORE_ENDPOINT="http://127.0.0.1:$s3"
export DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files
filer_collection=dispatch-e2e-objects
stack_buckets=
for ((index = 0; index < workers; index++)); do
  stack_buckets+=${stack_buckets:+,}$DISPATCH_E2E_FILE_STORE_BUCKET-worker-$index
done
export DISPATCH_E2E_FILE_STORE_STACK_BUCKETS=$stack_buckets
store_collections=$filer_collection,$DISPATCH_E2E_FILE_STORE_BUCKET,$stack_buckets
mkdir -p "$RUNNER_TEMP/weed"
weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 "${store_ports[@]}" \
  -filer.localSocket="$RUNNER_TEMP/filer.sock" -s3.localSocket="$RUNNER_TEMP/s3.sock" \
  -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
  -master.raftHashicorp -master.raftBootstrap -filer.collection="$filer_collection" \
  > "$RUNNER_TEMP/weed.log" 2>&1 &
store=$!
start_of "$store" store_start
printf '%s %s\n' "$store" "${store_start:-gone}" > "$RUNNER_TEMP/weed.pid.tmp"
mv -f "$RUNNER_TEMP/weed.pid.tmp" "$RUNNER_TEMP/weed.pid"
ready_status=0
{
  (cd "$GITHUB_WORKSPACE" && exec setsid "$scripts/dispatch-browser-wait-for-store.sh" "$store" "$store_collections") &
  readiness=$!
  sleep 180 &
  ready_bound=$!
  wait -n -p ready_ended "$readiness" "$ready_bound" || ready_status=$?
}
if [ "${ready_ended-}" = "$ready_bound" ]; then
  ready_status=124
  stop_tree "$readiness" || true
  end_child KILL "$readiness" || true
  readiness=
elif [ "${ready_ended-}" = "$readiness" ]; then
  readiness=
fi
end_child TERM "$ready_bound" || true
ready_bound=
if [ "$ready_status" -ne 0 ]; then
  echo "::error::the target's file-store readiness failed (exit $ready_status; 124 is the 180 s bound)"
  cat "$RUNNER_TEMP/weed.log"
  exit "$ready_status"
fi
fi
mkfifo "$RUNNER_TEMP/playwright.pipe"
tee "$RUNNER_TEMP/playwright-log.txt" < "$RUNNER_TEMP/playwright.pipe" &
reporter=$!
read -r -a project_args <<< "${projects//$'\n'/ }"
reporters=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts
junit_env=()
if [ -n "${XML_OUTPUT_FILE:-}" ]; then
  reporters+=,junit
  junit_env=(PLAYWRIGHT_JUNIT_OUTPUT_FILE="$XML_OUTPUT_FILE" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1)
fi
NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\"" \
  env --default-signal=INT,QUIT "${junit_env[@]}" setsid bun x playwright test --config e2e/playwright.config.ts "${project_args[@]}" "${specs[@]}" "${shard_args[@]}" --workers "$workers" \
  --output "$RUNNER_TEMP/test-results" \
  --reporter="$reporters" > "$RUNNER_TEMP/playwright.pipe" 2>&1 &
browser=$!
status=0
wait "$browser" || status=$?
stop_browser
stop_owned_group "$sampler" TERM 5 sampler
sampler=
report_status=0
wait "$reporter" || report_status=$?
reporter=
[ "$status" -ne 0 ] || status=$report_status
if [ "$status" -eq 0 ] &&
   [ ! -s "$report/rows/$leg.selection.jsonl" ]; then
  echo "::error::$leg selected no rows in the full lane" >&2
  status=1
fi
if [ "$status" -eq 0 ]; then
  for spec in "${input_specs[@]}"; do
    file=${spec#e2e/}
    if ! jq -e --arg file "$file" 'select(.[1] == $file)' \
      "$report/rows/$leg.selection.jsonl" > /dev/null; then
      echo "::error::$leg: $spec selected no full-lane rows" >&2
      status=1
    fi
  done
fi
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/playwright-log.txt" |
  tail -n 1 > "$report/rows/$leg.txt"
title="$leg"
"$scripts/dispatch-browser-samples.sh" report "$RUNNER_TEMP/dispatch-e2e-record" "$title" ||
  { report_status=$?; [ "$status" -ne 0 ] || status=$report_status; }
exit "$status"
