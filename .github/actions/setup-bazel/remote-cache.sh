#!/usr/bin/env bash
# setup-bazel's remote cache: whether a job uses it, and the bazel-remote process the job owns.
# decide writes use=true/false to GITHUB_OUTPUT. start takes the verified bazel-remote binary and
# its version, and starts it reading and writing the R2 bucket straight over HTTPS. GitHub's post
# action runs drain: it waits for queued uploads before the runner ends the cache process, and
# prints the calls the cache refused and the sizes of its folder and of Bazel's output bases.
set -euo pipefail

usage() {
  echo "::error::usage: remote-cache.sh decide | start <bazel-remote> <version> | drain | stop" >&2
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

# Every run of this repository that builds or tests uses the cache, with one credential: the one R2
# key reads and writes the R2 bucket, so no list of refs is kept here. A fork's run gets no secret,
# and runs uncached. A run Dependabot starts gets the Dependabot secret store, which holds no cache
# setting, so it runs uncached as a fork's does. The cache needs all four R2 settings: with
# REQUIRE_REMOTE_CACHE=true (ci.yaml), any other run that lacks one of them fails, naming each one
# it lacks.
decide() {
  require GITHUB_OUTPUT REPOSITORY
  case "${REQUIRE_REMOTE_CACHE:-false}" in
    true | false) ;;
    *) usage ;;
  esac
  case "${BUILDS:-}" in
    true) ;;
    false)
      echo "setup-bazel: no remote cache: this job runs no Bazel build or test"
      echo "use=false" >> "$GITHUB_OUTPUT"
      return
      ;;
    *) usage ;;
  esac
  if [ -n "${HEAD_REPOSITORY:-}" ] && [ "$HEAD_REPOSITORY" != "$REPOSITORY" ]; then
    echo "setup-bazel: no remote cache: this pull request is from a fork"
    echo "use=false" >> "$GITHUB_OUTPUT"
    return
  fi
  if [ "${ACTOR:-}" = 'dependabot[bot]' ]; then
    echo "setup-bazel: no remote cache: Dependabot started this run, and its secret store holds no cache setting"
    echo "use=false" >> "$GITHUB_OUTPUT"
    return
  fi
  local name
  local -a empty=()
  for name in LEGION_CACHE_R2_ENDPOINT LEGION_CACHE_R2_BUCKET LEGION_CACHE_R2_ACCESS_KEY_ID \
    LEGION_CACHE_R2_SECRET_ACCESS_KEY; do
    [ -n "${!name:-}" ] || empty+=("$name")
  done
  case "${#empty[@]}" in
    0)
      echo "use=true" >> "$GITHUB_OUTPUT"
      return
      ;;
  esac
  if [ "${REQUIRE_REMOTE_CACHE:-false}" = true ]; then
    fail "this run is neither from a fork nor started by Dependabot, so it must use the remote cache, and ${empty[*]} $([ "${#empty[@]}" = 1 ] && echo is || echo are) empty: set the repository secret of each name"
  fi
  case "${#empty[@]}" in
    4) echo "setup-bazel: no remote cache: the four R2 settings are empty" ;;
    *) echo "::warning::setup-bazel: the R2 cache needs ${empty[*]} as well, so this job does not use it" ;;
  esac
  echo "use=false" >> "$GITHUB_OUTPUT"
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

# A failed start stops what it started (trap below). A job's own process otherwise runs until the
# runner ends the job's processes, after its last step.
stop() {
  require RUNNER_TEMP
  stop_one bazel-remote 5
}

cache_prefix() {
  if [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] && [[ "${GITHUB_REF_NAME:-}" == scratch/* ]]; then
    printf 'scratch\n'
  fi
}

start() {
  local binary=$1 version=$2 grpc http deadline pid status=0 prefix=
  require BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS BAZEL_REMOTE_WAIT_SECONDS RUNNER_TEMP HOME
  # R2 takes zstd-compressed CAS blobs, under cas.v2/, a fraction of the bytes each one costs to
  # store and to download; its one key reads and writes, with no session token.
  require LEGION_CACHE_R2_ENDPOINT LEGION_CACHE_R2_BUCKET LEGION_CACHE_R2_ACCESS_KEY_ID \
    LEGION_CACHE_R2_SECRET_ACCESS_KEY
  grpc=$BAZEL_REMOTE_GRPC_ADDRESS
  http=$BAZEL_REMOTE_HTTP_ADDRESS
  local log="$RUNNER_TEMP/bazel-remote.log"
  if answers "$grpc" || answers "$http"; then
    fail "a bazel-remote listen address already answers"
  fi
  [ ! -e "$RUNNER_TEMP/bazel-remote.pid" ] ||
    fail "$RUNNER_TEMP/bazel-remote.pid already exists: an earlier start in this job left bazel-remote's process state"
  trap stop EXIT
  prefix=$(cache_prefix)
  # bazel-remote's S3 client sends each request over HTTPS to the endpoint's own host, with the
  # bucket in the path, signed for R2's region, auto, with no proxy between. It reads the key from
  # its environment, never from its command line, and an empty session token, so a token the step
  # inherits never goes with the R2 key. bazel-remote keeps each blob Bazel writes in its
  # --dir and queues it for the bucket; 16 uploaders send the queue in the background. Its check of
  # an action result's outputs stays on (its default; no --disable_grpc_ac_deps_check): it serves a
  # result only when every output blob the result names is in its --dir or the bucket, and answers
  # any other lookup as a miss.
  # --max_size, in GiB, takes the runner's disk from the build. A download reserves its blob's
  # uncompressed size until it ends, and one that does not fit beside the others is refused, which
  # fails Bazel's call. The downloads of this repository's builds reserve up to about 4.3 GiB at
  # once, and its largest blobs are 0.64 GiB, so 6 leaves room for two more of them. An eviction
  # loses no upload: bazel-remote opens a blob's file before it queues the upload, so it still sends
  # a file it has removed, and that file keeps its space, beyond --max_size, until it is sent.
  # Never print its log: its lines name the bucket.
  BAZEL_REMOTE_S3_ACCESS_KEY_ID="$LEGION_CACHE_R2_ACCESS_KEY_ID" \
    BAZEL_REMOTE_S3_SECRET_ACCESS_KEY="$LEGION_CACHE_R2_SECRET_ACCESS_KEY" \
    BAZEL_REMOTE_S3_SESSION_TOKEN="" \
    nohup "$binary" \
      --dir="$RUNNER_TEMP/bazel-remote" --max_size=6 --storage_mode=zstd \
      --grpc_address="$grpc" --http_address="$http" --num_uploaders=16 \
      --s3.auth_method=access_key --s3.region=auto \
      --s3.bucket="$LEGION_CACHE_R2_BUCKET" --s3.endpoint="$LEGION_CACHE_R2_ENDPOINT" --s3.prefix="$prefix" \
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
  # Read and write: Bazel uploads the result and outputs of each action it runs here
  # (--remote_upload_local_results). What a failing cache costs depends on the call it fails:
  # - A lookup that misses or fails runs the action here (RemoteSpawnCache.lookup). So does a
  #   lookup when the cache's capabilities could not be read, with --remote_local_fallback and
  #   --incompatible_remote_local_fallback_for_remote_cache; without both, that fails the action.
  # - With minimal downloads, cached outputs stay remote until a local action needs them.
  #   Bazel rewinds actions whose inputs disappeared and retries a cache-evicted build.
  # Each remote call has --remote_timeout as its deadline, and the read of one blob is one call
  # (GrpcCacheClient.bsAsyncStub): the largest test link input is about 643 MiB
  # (//packages/envoy/infra/host:host_test's GoLink), which a runner reads in about 15 s at the
  # 40-50 MiB/s its job logs show for one blob, so 120 s leaves room for a read several times
  # slower. A failed read retries from the bytes it has (--remote_retries), and each retryable
  # failed call counts toward the failure circuit breaker, which bounds what a failing cache costs:
  # once at least 10 remote calls were made in a 60-second window and more than 10 percent of them
  # failed, Bazel rejects remote calls for 60 s, then admits one call without retries. A retryable
  # failure of that call starts another 60 s. Its success, or an error that Bazel does not retry,
  # lets the command use the cache again.
  # Each Bazel command holds at most 100 calls to the cache at once: one connection
  # (--remote_max_connections) of 100 calls (--remote_max_concurrency_per_connection, set to Bazel
  # 8.9.0's default so that an upgrade that changes the default does not move the bound). Bazel's
  # default of 100 connections lets a command hold 10,000, and its input prefetcher
  # (AbstractActionInputPrefetcher.prefetchFiles) asks for every input a local action lacks at once.
  # bazel-remote holds a read buffer, a gRPC send buffer and a zstd decoder per blob read in flight.
  # A call's --remote_timeout starts once it holds a slot (GrpcCacheClient makes its stubs inside
  # withChannelFuture), so a call that waits for a slot does not time out on the wait.
  {
    echo "common --remote_cache=grpc://$grpc"
    echo "common --remote_upload_local_results=true"
    echo "common --remote_local_fallback"
    echo "common --incompatible_remote_local_fallback_for_remote_cache"
    echo "common --remote_timeout=120s"
    echo "common --remote_retries=3"
    echo "common --remote_retry_max_delay=1s"
    echo "common --experimental_circuit_breaker_strategy=failure"
    echo "common --experimental_remote_failure_rate_threshold=10"
    echo "common --experimental_remote_failure_window_interval=60s"
    echo "common --experimental_remote_min_call_count_to_compute_failure_rate=10"
    echo "common --experimental_remote_circuit_breaker_recovery_delay=60s"
    echo "common --remote_max_connections=1"
    echo "common --remote_max_concurrency_per_connection=100"
  } >> "$HOME/.bazelrc"
  trap - EXIT
  echo "setup-bazel: remote cache bazel-remote $version at grpc://$grpc, read/write, to the R2 bucket over HTTPS, zstd storage"
}

# An object key in bazel-remote's log is [<prefix>/]<ac or cas.v2>/<hash prefix>/<hash>.
# shellcheck disable=SC2016 # $0 is awk's line, which awk expands, not the shell
readonly log_awk='
  function hex64(s) { return length(s) == 64 && s !~ /[^0-9a-f]/ }
  function after(marker) { return substr($0, index($0, marker) + length(marker)) }
  function object(key,    part, n) {
    n = split(key, part, "/")
    if (n < 3 || !hex64(part[n]) || substr(part[n], 1, 2) != part[n - 1]) return ""
    if (part[n - 2] == "ac") return "ac:" part[n]
    if (part[n - 2] == "cas.v2") return "cas:" part[n]
    return ""
  }
'

# Bazel's successful writes enter the proxy's queue; the runner can exit once their uploads finish.
pending_uploads() {
  awk "$log_awk"'
    # The blob a ByteStream resource name names: its one path segment of 64 hex digits.
    function blob(name,    part, n, i) {
      n = split(name, part, "/")
      for (i = 1; i <= n; i++) if (hex64(part[i])) return part[i]
      return ""
    }
    BEGIN { empty = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" }
    index($0, "GRPC BYTESTREAM WRITE COMPLETED: ") {
      split(after("GRPC BYTESTREAM WRITE COMPLETED: "), field, " ")
      hash = blob(field[1])
      if (hash != "" && hash != empty) accepted["cas:" hash] = 1
      next
    }
    index($0, "GRPC CAS PUT ") {
      split(after("GRPC CAS PUT "), field, " ")
      if (field[2] == "OK" && hex64(field[1]) && field[1] != empty) accepted["cas:" field[1]] = 1
      next
    }
    index($0, "GRPC AC PUT ") {
      split(after("GRPC AC PUT "), field, " ")
      if (field[2] == "OK" && hex64(field[1])) accepted["ac:" field[1]] = 1
      next
    }
    index($0, "S3 UPLOAD ") {
      split(after("S3 UPLOAD "), field, " ")
      key = object(field[2])
      if (key != "" && field[3] != "") complete[key] = 1
      next
    }
    index($0, "S3 DOWNLOAD ") {
      split(after("S3 DOWNLOAD "), field, " ")
      key = object(field[2])
      if (key != "" && field[3] == "OK") complete[key] = 1
      next
    }
    index($0, "too many uploads queued") { dropped++ }
    END {
      for (key in accepted) if (!(key in complete)) missing++
      print (missing > dropped ? missing - dropped : 0)
    }
  ' "$1"
}

drain() {
  require RUNNER_TEMP
  local seconds=${BAZEL_REMOTE_DRAIN_SECONDS:-60} log="$RUNNER_TEMP/bazel-remote.log"
  local pid stamp deadline pending
  [[ $seconds =~ ^[0-9]+$ ]] ||
    fail "BAZEL_REMOTE_DRAIN_SECONDS is '$seconds', not a whole number of seconds"
  if [ ! -r "$RUNNER_TEMP/bazel-remote.pid" ] || [ ! -r "$log" ]; then
    return 0
  fi
  read -r pid stamp < "$RUNNER_TEMP/bazel-remote.pid"
  deadline=$((SECONDS + 10#$seconds))
  while [ "$SECONDS" -lt "$deadline" ] && owned "$pid" "$stamp"; do
    pending=$(pending_uploads "$log")
    [ "$pending" -gt 0 ] || break
    sleep 0.2
  done
}

# Bazel builds on after a refused call, so without this line nothing shows that --max_size is too low.
print_refusals() {
  local refused level=
  refused=$(grep -cF "is larger than the cache's maximum size" "$RUNNER_TEMP/bazel-remote.log") || true
  if [ "$refused" != 0 ]; then level=::warning::; fi
  echo "${level}setup-bazel: calls bazel-remote refused because --max_size left no room: ${refused:-not known}"
}

# A full disk ends a job with no word of what filled it, so each job's log gives these sizes.
print_sizes() {
  local seconds=${BAZEL_REMOTE_SIZE_SECONDS:-20} workspace=$GITHUB_WORKSPACE measured size i
  local -a names=("bazel-remote's folder" "the build's Bazel output base" "the comparison's Bazel output base")
  local -a folders
  # ci.yaml and main-cache.yaml build a pull request in source/, beside the checkout they trust.
  if [ -d "$workspace/source" ]; then workspace+=/source; fi
  # Bazel names a workspace's output base by the MD5 of its path. `bazel info output_base` would
  # start a server for it.
  folders=(
    "$RUNNER_TEMP/bazel-remote"
    "$HOME/.cache/bazel/_bazel_$(id -un)/$(printf %s "$workspace" | md5sum | cut -c1-32)"
    "$RUNNER_TEMP"/bazel-diff.*/base-output
  )
  # du prints each folder's line as it finishes that folder, so the time limit loses only the rest.
  measured=$(timeout "$seconds" du -sm -- "${folders[@]}" 2>/dev/null) || true
  for i in "${!names[@]}"; do
    size=$(FOLDER=${folders[i]} awk -F '\t' '$2 == ENVIRON["FOLDER"] { print $1 " MiB" }' <<< "$measured")
    if [ ! -d "${folders[i]}" ]; then size=absent; fi
    echo "setup-bazel: ${names[i]}: ${size:-not measured within $seconds s}"
  done
}

capture() {
  require RUNNER_TEMP GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_JOB
  local log="$RUNNER_TEMP/bazel-remote.log" output="$RUNNER_TEMP/bazel-bep" scope pending
  [ -r "$log" ] || return 0
  drain
  pending=$(pending_uploads "$log")
  scope=$(cache_prefix)
  mkdir -p "$output"
  python3 "$(dirname "${BASH_SOURCE[0]}")/cache-access.py" "$log" "$output/cache-access.jsonl" \
    "github:$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT:$GITHUB_JOB" "${scope:-shared}" "$pending"
}

verb=${1:-}
case "$verb" in
  decide) [ "$#" -eq 1 ] || usage; decide ;;
  start) [ "$#" -eq 3 ] || usage; start "$2" "$3" ;;
  drain) [ "$#" -eq 1 ] || usage; drain; print_refusals; print_sizes ;;
  capture) [ "$#" -eq 1 ] || usage; capture ;;
  stop) [ "$#" -eq 1 ] || usage; stop ;;
  *) usage ;;
esac
