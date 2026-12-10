#!/usr/bin/env bash
# setup-bazel's reader decision and owned processes.
# decide writes read=true/false to GITHUB_OUTPUT. start takes the verified bazel-remote binary and
# its version, and starts it reading the bucket over HTTPS, straight from S3. stop ends it.
set -euo pipefail

# The OIDC subjects the cache reader role's trust admits, after this repository's own prefix,
# declared by deploy/aws/ci-cache/Pulumi.yaml.
# A pull_request event's subject is `pull_request`; every other event's is `ref:` and the run's
# GITHUB_REF. A change to the role's list is a change to this one.
ADMITTED_SUBJECTS=(
  pull_request
  'ref:refs/heads/gh-readonly-queue/main/*'
  ref:refs/heads/main
  'ref:refs/heads/scratch/*'
  'ref:refs/heads/automation/merge-bot/*'
)

usage() {
  echo "::error::usage: remote-cache.sh decide | signed-in | start <bazel-remote> <version> | stop" >&2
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
  # A run whose subject the trust does not admit, such as a dispatch on a pull request's own
  # legion/<KEY> branch, makes no sign-in, which the role would refuse, and reads no cache.
  require GITHUB_EVENT_NAME GITHUB_REF
  local subject=ref:$GITHUB_REF pattern
  [ "$GITHUB_EVENT_NAME" != pull_request ] || subject=pull_request
  for pattern in "${ADMITTED_SUBJECTS[@]}"; do
    # shellcheck disable=SC2053 # each pattern is a glob, as the trust's StringLike reads it
    if [[ $subject == $pattern ]]; then
      echo "read=true" >> "$GITHUB_OUTPUT"
      return
    fi
  done
  echo "::warning::setup-bazel: no remote cache: the cache reader role's trust admits no $GITHUB_EVENT_NAME run on $GITHUB_REF, so every target this job asks for runs"
  echo "read=false" >> "$GITHUB_OUTPUT"
}

# Only callers whose newly added workflow trust is awaiting application may keep running after a
# refused sign-in. The outcome is the credential action's actual outcome, never the admission
# decision. Every other sign-in failure remains a failed setup.
signed_in() {
  require GITHUB_OUTPUT SIGN_IN_OUTCOME
  if [ "$SIGN_IN_OUTCOME" = success ]; then
    echo "read=true" >> "$GITHUB_OUTPUT"
    return
  fi
  echo "read=false" >> "$GITHUB_OUTPUT"
  if [ "${READER_TRUST:-}" = pending ]; then
    echo "::warning::setup-bazel: reader trust is pending; sign-in failed, so no remote cache is read and every requested target still runs"
    return
  fi
  fail "cache reader sign-in failed"
}

answers() {
  (exec 3<>"/dev/tcp/${1%:*}/${1##*:}") 2>/dev/null
}

# A PID can be reused between Actions steps. Keep Linux's process start time with it, and never
# signal a different process. A zombie has already closed its sockets.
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

wait_gone() {
  local deadline=$((SECONDS + $3))
  while owned "$1" "$2"; do
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 0.2
  done
}

stop_one() {
  local name=$1 seconds=$2 pid stamp status=0
  [ -f "$RUNNER_TEMP/$name.pid" ] || return 0
  read -r pid stamp < "$RUNNER_TEMP/$name.pid"
  if owned "$pid" "$stamp"; then
    kill -TERM "$pid" 2>/dev/null || true
    if ! wait_gone "$pid" "$stamp" "$seconds"; then
      kill -KILL "$pid" 2>/dev/null || true
      echo "::warning::setup-bazel: $name did not stop within $seconds s" >&2
      status=1
      # KILL requests exit; it does not wait for sockets and the process identity to disappear.
      # Keep the PID state if even forced termination cannot be observed within another 5 s.
      if ! wait_gone "$pid" "$stamp" 5; then
        echo "::error::setup-bazel: $name still runs after KILL; keeping its process state" >&2
        return 1
      fi
    fi
  fi
  rm -f "$RUNNER_TEMP/$name.pid" || status=1
  return "$status"
}

stop() {
  require RUNNER_TEMP
  stop_one bazel-remote 5
}

start() {
  local binary=$1 version=$2 grpc http deadline pid status=0 prefix=
  require LEGION_CACHE_BUCKET LEGION_CACHE_REGION AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY \
    AWS_SESSION_TOKEN BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS \
    BAZEL_REMOTE_WAIT_SECONDS RUNNER_TEMP HOME
  grpc=$BAZEL_REMOTE_GRPC_ADDRESS
  http=$BAZEL_REMOTE_HTTP_ADDRESS
  local log="$RUNNER_TEMP/bazel-remote.log"
  if answers "$grpc" || answers "$http"; then
    fail "a bazel-remote listen address already answers"
  fi
  [ ! -e "$RUNNER_TEMP/bazel-remote.pid" ] ||
    fail "reader process state already exists; stop the owned reader before another start"
  trap stop EXIT
  # Match bazel-cache's namespaceOf(event, branch), using GitHub's ref name as daily does.
  if [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] && [[ "${GITHUB_REF_NAME:-}" == scratch/* ]]; then
    prefix=scratch
  fi
  # bazel-remote's S3 client sends each request over HTTPS to the host it builds from the endpoint
  # (minio-go's dual-stack host for an Amazon endpoint), with no proxy between.
  # Never print its log: its startup lines name the bucket.
  BAZEL_REMOTE_S3_ACCESS_KEY_ID="$AWS_ACCESS_KEY_ID" \
    BAZEL_REMOTE_S3_SECRET_ACCESS_KEY="$AWS_SECRET_ACCESS_KEY" \
    BAZEL_REMOTE_S3_SESSION_TOKEN="$AWS_SESSION_TOKEN" \
    nohup "$binary" \
      --dir="$RUNNER_TEMP/bazel-remote" --max_size=20 --storage_mode=uncompressed \
      --grpc_address="$grpc" --http_address="$http" --num_uploaders=0 \
      --s3.auth_method=access_key --s3.region="$LEGION_CACHE_REGION" \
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
  # Read only, with the outage settings: once failed remote calls reach the circuit breaker's
  # minimum sample and its failure threshold, the breaker rejects later remote calls, and the
  # actions still run locally. Bazel's default --remote_download_outputs=toplevel stays, since
  # steps run a binary a `bazel build` made (envoy-go-build's), and a test's testlogs are fetched
  # so the job's steps read them from the runner.
  {
    echo "common --remote_cache=grpc://$grpc"
    echo "common --remote_upload_local_results=false"
    echo "common --remote_download_regex=.*testlogs/.*"
    echo "common --remote_timeout=10s"
    echo "common --remote_retries=1"
    echo "common --remote_retry_max_delay=1s"
    echo "common --experimental_circuit_breaker_strategy=failure"
    echo "common --experimental_remote_failure_rate_threshold=10"
    echo "common --experimental_remote_failure_window_interval=60s"
  } >> "$HOME/.bazelrc"
  trap - EXIT
  echo "setup-bazel: remote cache bazel-remote $version at grpc://$grpc, read only, reading S3 over HTTPS"
}

verb=${1:-}
case "$verb" in
  decide) [ "$#" -eq 1 ] || usage; decide ;;
  signed-in) [ "$#" -eq 1 ] || usage; signed_in ;;
  start) [ "$#" -eq 3 ] || usage; start "$2" "$3" ;;
  stop) [ "$#" -eq 1 ] || usage; stop ;;
  *) usage ;;
esac
