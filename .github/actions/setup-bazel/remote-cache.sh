#!/usr/bin/env bash
# setup-bazel's reader decision and owned processes.
# why: .github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads
# decide writes read=true/false to GITHUB_OUTPUT. start takes the verified bazel-remote binary,
# its version and the built bazel-s3proxy binary. stop ends the reader, then drains its recorder.
set -euo pipefail

usage() {
  echo "::error::usage: remote-cache.sh decide | start <bazel-remote> <version> <bazel-s3proxy> | stop | finish <results>" >&2
  exit 2
}

fail() {
  echo "::error::setup-bazel: $1" >&2
  exit 1
}

require() {
  local name
  for name in "$@"; do
    if [ -z "${!name:-}" ]; then
      echo "::error::setup-bazel: remote-cache.sh $verb needs $name, which is empty" >&2
      exit 2
    fi
  done
}

decide() {
  require GITHUB_OUTPUT REPOSITORY
  case "${BUILDS:-}" in
    true) ;;
    false)
      echo "setup-bazel: no remote cache: this job runs no Bazel build or test"
      echo "read=false" >> "$GITHUB_OUTPUT"
      return
      ;;
    *) usage ;;
  esac
  if [ -n "${HEAD_REPOSITORY:-}" ] && [ "$HEAD_REPOSITORY" != "$REPOSITORY" ]; then
    echo "setup-bazel: no remote cache: this pull request is from a fork"
    echo "read=false" >> "$GITHUB_OUTPUT"
    return
  fi
  local name
  for name in LEGION_CACHE_BUCKET LEGION_CACHE_REGION LEGION_CACHE_READER_ROLE; do
    if [ -z "${!name:-}" ]; then
      echo "setup-bazel: no remote cache: $name is empty"
      echo "read=false" >> "$GITHUB_OUTPUT"
      return
    fi
  done
  echo "read=true" >> "$GITHUB_OUTPUT"
}

answers() {
  (exec 3<>"/dev/tcp/${1%:*}/${1##*:}") 2>/dev/null
}

# A PID can be reused between Actions steps. Keep Linux's process start time with it, and never
# signal a different process. A zombie has already closed its sockets and flushed its record.
process_stamp() {
  local stat rest
  local -a fields
  IFS= read -r stat 2>/dev/null < "/proc/$1/stat" || return 1
  rest=${stat##*) }
  read -r -a fields <<< "$rest"
  [ "${fields[0]}" != Z ] || return 1
  printf '%s\n' "${fields[19]}"
}

remember() {
  local stamp
  stamp=$(process_stamp "$2") || return 1
  printf '%s %s\n' "$2" "$stamp" > "$RUNNER_TEMP/$1.pid"
}

owned() {
  local current
  current=$(process_stamp "$1") || return 1
  [ "$current" = "$2" ]
}

stop_one() {
  local name=$1 seconds=$2 pid stamp deadline status=0
  [ -f "$RUNNER_TEMP/$name.pid" ] || return 0
  read -r pid stamp < "$RUNNER_TEMP/$name.pid"
  if owned "$pid" "$stamp"; then
    kill -TERM "$pid" 2>/dev/null || true
    deadline=$((SECONDS + seconds))
    while owned "$pid" "$stamp"; do
      if [ "$SECONDS" -ge "$deadline" ]; then
        kill -KILL "$pid" 2>/dev/null || true
        echo "::warning::setup-bazel: $name did not stop within $seconds s" >&2
        status=1
        break
      fi
      sleep 0.2
    done
  fi
  rm -f "$RUNNER_TEMP/$name.pid" || status=1
  return "$status"
}

stop() {
  require RUNNER_TEMP
  # Stop new S3 work before the proxy's own 30-second drain. Keep all records after cleanup.
  local status=0
  stop_one bazel-remote 5 || status=1
  stop_one bazel-s3proxy 35 || status=1
  return "$status"
}

finish() {
  local results=$1 status=0
  stop || status=$?
  local -a records
  shopt -s nullglob
  records=("$RUNNER_TEMP/bazel-s3-requests/"*.jsonl)
  if [ "${#records[@]}" -gt 0 ]; then
    mkdir -p "$results"
    cat -- "${records[@]}" > "$results/s3-requests.jsonl"
  fi
  return "$status"
}

start() {
  local binary=$1 version=$2 recorder=$3 grpc http deadline pid status=0 line proxy_url prefix=
  require LEGION_CACHE_BUCKET LEGION_CACHE_REGION AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY \
    AWS_SESSION_TOKEN BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS \
    BAZEL_REMOTE_WAIT_SECONDS RUNNER_TEMP HOME
  grpc=$BAZEL_REMOTE_GRPC_ADDRESS
  http=$BAZEL_REMOTE_HTTP_ADDRESS
  local log="$RUNNER_TEMP/bazel-remote.log" proxy_log="$RUNNER_TEMP/bazel-s3proxy.log"
  if answers "$grpc" || answers "$http"; then
    fail "a bazel-remote listen address already answers"
  fi
  [ ! -e "$RUNNER_TEMP/bazel-remote.pid" ] && [ ! -e "$RUNNER_TEMP/bazel-s3proxy.pid" ] ||
    fail "reader process state already exists; stop the owned reader before another start"
  mkdir -p "$RUNNER_TEMP/bazel-s3-requests"
  trap stop EXIT
  # The proxy creates its record before it announces its kernel-selected loopback port. It is
  # ready before bazel-remote can send even its startup bucket check. Never print provider logs:
  # bazel-remote's startup log includes the bucket, unlike s3record's private-value-free record.
  nohup "$recorder" --endpoint s3.us-east-1.amazonaws.com --bucket "$LEGION_CACHE_BUCKET" \
    --records "$RUNNER_TEMP/bazel-s3-requests" --name s3-requests \
    </dev/null >"$proxy_log" 2>&1 &
  pid=$!
  remember bazel-s3proxy "$pid" || fail "bazel-s3proxy exited before startup"
  deadline=$((SECONDS + BAZEL_REMOTE_WAIT_SECONDS))
  while :; do
    if IFS= read -r line < "$proxy_log" && [[ "$line" == 'bazel-s3proxy listening on http://127.0.0.1:'* ]]; then
      proxy_url=${line#*listening on }
      if answers "${proxy_url#http://}"; then break; fi
    fi
    kill -0 "$pid" 2>/dev/null || fail "bazel-s3proxy exited before its listen address answered"
    [ "$SECONDS" -lt "$deadline" ] || fail "bazel-s3proxy did not become ready within $BAZEL_REMOTE_WAIT_SECONDS s"
    sleep 0.2
  done
  # Match bazel-cache's namespaceOf(event, branch), using GitHub's ref name as daily does.
  if [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] && [[ "${GITHUB_REF_NAME:-}" == scratch/* ]]; then
    prefix=scratch
  fi
  HTTP_PROXY="$proxy_url" http_proxy="$proxy_url" NO_PROXY='' no_proxy='' \
    BAZEL_REMOTE_S3_ACCESS_KEY_ID="$AWS_ACCESS_KEY_ID" \
    BAZEL_REMOTE_S3_SECRET_ACCESS_KEY="$AWS_SECRET_ACCESS_KEY" \
    BAZEL_REMOTE_S3_SESSION_TOKEN="$AWS_SESSION_TOKEN" \
    nohup "$binary" \
      --dir="$RUNNER_TEMP/bazel-remote" --max_size=20 --storage_mode=uncompressed \
      --grpc_address="$grpc" --http_address="$http" --num_uploaders=0 \
      --s3.disable_ssl --s3.auth_method=access_key --s3.region="$LEGION_CACHE_REGION" \
      --s3.bucket="$LEGION_CACHE_BUCKET" --s3.endpoint=s3.us-east-1.amazonaws.com --s3.prefix="$prefix" \
      </dev/null >"$log" 2>&1 &
  pid=$!
  remember bazel-remote "$pid" || fail "bazel-remote exited before startup"
  deadline=$((SECONDS + BAZEL_REMOTE_WAIT_SECONDS))
  until answers "$grpc"; do
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" || status=$?
      fail "bazel-remote exited with status $status before its gRPC port answered"
    fi
    [ "$SECONDS" -lt "$deadline" ] || fail "bazel-remote's gRPC port did not answer within $BAZEL_REMOTE_WAIT_SECONDS s"
    sleep 0.2
  done
  {
    echo "common --remote_cache=grpc://$grpc"
    echo "common --remote_upload_local_results=false"
    echo "common --remote_download_minimal"
    echo "common --remote_download_regex=.*testlogs/.*"
    echo "common --remote_timeout=10s"
    echo "common --remote_retries=1"
    echo "common --remote_retry_max_delay=1s"
    echo "common --experimental_circuit_breaker_strategy=failure"
    echo "common --experimental_remote_failure_rate_threshold=10"
    echo "common --experimental_remote_failure_window_interval=60s"
  } >> "$HOME/.bazelrc"
  trap - EXIT
  echo "setup-bazel: remote cache bazel-remote $version at grpc://$grpc, read only"
  echo "setup-bazel: S3 request records: $RUNNER_TEMP/bazel-s3-requests/s3-requests.jsonl"
}

verb=${1:-}
case "$verb" in
  decide) [ "$#" -eq 1 ] || usage; decide ;;
  start) [ "$#" -eq 4 ] || usage; start "$2" "$3" "$4" ;;
  stop) [ "$#" -eq 1 ] || usage; stop ;;
  finish) [ "$#" -eq 2 ] || usage; finish "$2" ;;
  *) usage ;;
esac
