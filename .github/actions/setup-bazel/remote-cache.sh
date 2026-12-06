#!/usr/bin/env bash
# The remote cache a Bazel job reads: .github/actions/setup-bazel runs this in two steps, and
# .github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads says why each part is what it is.
#
#   remote-cache.sh decide
#       Writes `read=true` or `read=false` to $GITHUB_OUTPUT. A job reads the remote cache when it
#       builds or tests (BUILDS is `true`), its run is no fork's (HEAD_REPOSITORY, the head
#       repository of the run's pull request, is empty, as on a merge group, or is REPOSITORY),
#       and LEGION_CACHE_BUCKET is not empty: the caller's workflow sets it in its `env:` from the
#       repository's secret of that name, and a fork's run gets no secret. Otherwise it prints one
#       line, `setup-bazel: no remote cache: <why>`, and the job runs every target it asks for and
#       fails no step for it. It never prints the bucket's name.
#
#   remote-cache.sh start <bazel-remote> <version>
#       Starts <bazel-remote> (the binary of that version) in the background for the bucket
#       LEGION_CACHE_BUCKET names, listening on BAZEL_REMOTE_GRPC_ADDRESS and
#       BAZEL_REMOTE_HTTP_ADDRESS, holding its own entries in $RUNNER_TEMP/bazel-remote and
#       uploading nothing. It waits up to BAZEL_REMOTE_WAIT_SECONDS for the gRPC port to answer,
#       then adds to ~/.bazelrc the lines that read the cache there, read only, with the outage
#       settings of R20, and prints `setup-bazel: remote cache bazel-remote <version> at
#       grpc://<address> …`. bazel-remote's output is $RUNNER_TEMP/bazel-remote.log, and its
#       process id is in $RUNNER_TEMP/bazel-remote.pid. A port something already answers on, a
#       bazel-remote that exits first, and a port that does not answer in time each fail with an
#       ::error:: line that names the cause, the last two after the log; none of them adds a line
#       to ~/.bazelrc.
#
# Exit 0 on success, 2 on incorrect usage (a verb, an argument or a variable missing), 1 on any
# other failure.
set -euo pipefail

usage() {
  echo "::error::usage: remote-cache.sh decide | remote-cache.sh start <bazel-remote> <version>" >&2
  exit 2
}

fail() {
  echo "::error::setup-bazel: $1" >&2
  exit 1
}

# require <name>...: each variable is set and not empty.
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
  case "${BUILDS:-}" in
    true) ;;
    false)
      echo "setup-bazel: no remote cache: this job runs no Bazel build or test (its restore-cache or restore-disk-cache input is 'false')"
      echo "read=false" >> "$GITHUB_OUTPUT"
      return
      ;;
    *)
      echo "::error::setup-bazel: remote-cache.sh decide takes BUILDS true or false, and it is '${BUILDS:-}'" >&2
      exit 2
      ;;
  esac
  require REPOSITORY GITHUB_OUTPUT
  if [ -n "${HEAD_REPOSITORY:-}" ] && [ "$HEAD_REPOSITORY" != "$REPOSITORY" ]; then
    echo "setup-bazel: no remote cache: this run is of a pull request from the fork $HEAD_REPOSITORY, which gets none of $REPOSITORY's secrets, so every target runs here"
    echo "read=false" >> "$GITHUB_OUTPUT"
    return
  fi
  if [ -z "${LEGION_CACHE_BUCKET:-}" ]; then
    echo "setup-bazel: no remote cache: LEGION_CACHE_BUCKET is empty in this job's environment (the workflow sets it from the secret of that name, which a run that holds no secret leaves empty), so every target runs here"
    echo "read=false" >> "$GITHUB_OUTPUT"
    return
  fi
  echo "read=true" >> "$GITHUB_OUTPUT"
}

# answers <host:port>: true when a TCP connection to it opens.
answers() {
  (exec 3<>"/dev/tcp/${1%:*}/${1##*:}") 2>/dev/null
}

start() {
  local binary=$1 version=$2 grpc http deadline pid status=0
  require LEGION_CACHE_BUCKET BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS \
    BAZEL_REMOTE_WAIT_SECONDS RUNNER_TEMP HOME
  grpc=$BAZEL_REMOTE_GRPC_ADDRESS
  http=$BAZEL_REMOTE_HTTP_ADDRESS
  local log="$RUNNER_TEMP/bazel-remote.log"
  # Something else on the port would answer the wait below while bazel-remote fails to bind it.
  if answers "$grpc"; then
    fail "something already answers on $grpc, the gRPC address bazel-remote must listen on"
  fi
  # ---- THE PROVIDER'S PLACE ----
  # The sign-in to the bucket LEGION_CACHE_BUCKET names, and the flags that make bazel-remote read
  # through to it, go here, into provider_flags; the issue's spec gives the provider's setup.
  # A credentials file the sign-in writes stays out of the workspace: the root package's
  # glob(["**"]) would hold it, a new name in each run, and a test could read it.
  # Until then bazel-remote serves the job from its own directory alone, empty at the job's start,
  # so every read misses and every target runs.
  local -a provider_flags=()
  # ---- end of the provider's place ----
  nohup "$binary" \
    --dir="$RUNNER_TEMP/bazel-remote" \
    --max_size=20 \
    --storage_mode=uncompressed \
    --grpc_address="$grpc" \
    --http_address="$http" \
    "${provider_flags[@]}" \
    --num_uploaders=0 \
    </dev/null >"$log" 2>&1 &
  pid=$!
  echo "$pid" > "$RUNNER_TEMP/bazel-remote.pid"
  deadline=$((SECONDS + BAZEL_REMOTE_WAIT_SECONDS))
  until answers "$grpc"; do
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" || status=$?
      cat -- "$log" >&2
      fail "bazel-remote exited with status $status before its gRPC port $grpc answered; its log is above"
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      kill "$pid" 2>/dev/null || true
      cat -- "$log" >&2
      fail "bazel-remote's gRPC port $grpc did not answer within $BAZEL_REMOTE_WAIT_SECONDS s; its log is above"
    fi
    sleep 0.2
  done
  # Every Bazel command of the job reads the cache through it (`common`), uploads nothing to it,
  # and downloads only what a later action or step reads, and the test logs, which the job keeps.
  # The outage settings of R20 make a read the bucket does not answer end within seconds, and the
  # circuit breaker stops reading for the invocation once a tenth of its calls in a minute fail.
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
  echo "setup-bazel: remote cache bazel-remote $version at grpc://$grpc, read only (it uploads nothing, and Bazel uploads nothing to it); its log is $log"
}

verb=${1:-}
case "$verb" in
  decide)
    [ "$#" -eq 1 ] || usage
    decide
    ;;
  start)
    [ "$#" -eq 3 ] || usage
    start "$2" "$3"
    ;;
  *) usage ;;
esac
