#!/usr/bin/env bash
# setup-bazel's remote cache: whether a job uses it, and the bazel-remote process the job owns.
# decide writes use=true/false to GITHUB_OUTPUT. start takes the verified bazel-remote binary and
# its version, and starts it reading and writing the R2 bucket straight over HTTPS. drain, which
# .github/actions/remote-cache-drain runs at the job's end, waits a bounded time for the uploads
# bazel-remote has queued, and counts the job's remote hits and the bytes it downloaded from the
# bucket. stop ends the process start owns: it is start's cleanup when a start fails, and the tests
# call it as a verb; no workflow step runs it.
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
  if [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] && [[ "${GITHUB_REF_NAME:-}" == scratch/* ]]; then
    prefix=scratch
  fi
  # bazel-remote's S3 client sends each request over HTTPS to the endpoint's own host, with the
  # bucket in the path, signed for R2's region, auto, with no proxy between. It reads the key from
  # its environment, never from its command line, and an empty session token, so a token the step
  # inherits never goes with the R2 key. bazel-remote keeps each blob Bazel writes in its
  # --dir and queues it for the bucket; 16 uploaders send the queue in the background. Its check of
  # an action result's outputs stays on (its default; no --disable_grpc_ac_deps_check): it serves a
  # result only when every output blob the result names is in its --dir or the bucket, and answers
  # any other lookup as a miss.
  # Never print its log: its lines name the bucket.
  BAZEL_REMOTE_S3_ACCESS_KEY_ID="$LEGION_CACHE_R2_ACCESS_KEY_ID" \
    BAZEL_REMOTE_S3_SECRET_ACCESS_KEY="$LEGION_CACHE_R2_SECRET_ACCESS_KEY" \
    BAZEL_REMOTE_S3_SESSION_TOKEN="" \
    nohup "$binary" \
      --dir="$RUNNER_TEMP/bazel-remote" --max_size=20 --storage_mode=zstd \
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
  # failed, Bazel rejects every later remote call of the command.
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
    echo "common --remote_max_connections=1"
    echo "common --remote_max_concurrency_per_connection=100"
  } >> "$HOME/.bazelrc"
  trap - EXIT
  echo "setup-bazel: remote cache bazel-remote $version at grpc://$grpc, read/write, to the R2 bucket over HTTPS, zstd storage"
}

# The awk functions drain_counts, drain_hits and drain_downloads share, put before each one's
# program: hex64(s), whether s is 64 lowercase hex digits, a SHA-256 digest as bazel-remote's log
# prints it; after(marker), the rest of the line after the first marker in it; and object(key),
# kind:hash of an object key bazel-remote's S3 client names in zstd storage mode,
# [<prefix>/]<ac or cas.v2>/<first two digits of hash>/<hash>, with kind ac or cas.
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

# Prints five counts from bazel-remote's log: the uploads it accepted and has not shown finished,
# less those it dropped; those whose every finished upload failed; those it dropped because its
# upload queue was full; every upload it accepted; and those of them it shows stored. An accepted
# upload is a blob Bazel wrote (a ByteStream write, a CAS put or an action cache put) other than
# the empty blob in the CAS, which bazel-remote never sends. An S3 UPLOAD line for its key shows it
# finished, with OK or the error that failed it, and an S3 DOWNLOAD that found it in the bucket
# shows it there. A drop names no blob, so the drops are taken off as a count: a blob dropped twice
# is taken off twice, which can end the wait before another blob's upload finishes, and
# bazel-remote drops only once max_queued_uploads (1,000,000, its default, which start keeps)
# uploads are queued. It prints no line of the log: they name the bucket.
drain_counts() {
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
      if (key != "") {
        complete[key] = 1
        if (field[3] == "OK") stored[key] = 1
      }
      next
    }
    index($0, "S3 DOWNLOAD ") {
      split(after("S3 DOWNLOAD "), field, " ")
      key = object(field[2])
      if (key != "" && field[3] == "OK") complete[key] = stored[key] = 1
      next
    }
    index($0, "too many uploads queued") { dropped++ }
    END {
      for (key in accepted) {
        total++
        if (!(key in complete)) missing++
        else if (!(key in stored)) failed++
        else kept++
      }
      pending = missing > dropped ? missing - dropped : 0
      print pending + 0, failed + 0, dropped + 0, total + 0, kept + 0
    }
  ' "$1"
}

# Prints three counts of the action cache entries the job read from the cache and did not write
# itself, from bazel-remote's log (a GRPC AC GET line that ends OK, less each key of a GRPC AC PUT
# line that ends OK) and from bazel-remote's own directory, where each entry it served is kept:
# test, an entry with an output under testlogs/ (a test's log or XML, which only a test action
# writes); build, any other entry; and unread, an entry no longer in the directory to read. A key
# counts once however often it was read, and one grep reads every entry found, since a job can read
# thousands. It prints no line of the log: they name the bucket.
drain_hits() {
  local log=$1 dir=$2 hash test=0 unread=0
  local -a entries found=()
  while read -r hash; do
    entries=("$dir/ac.v2/${hash:0:2}/$hash"-*)
    if [ -f "${entries[0]}" ]; then
      found+=("${entries[0]}")
    else
      unread=$((unread + 1))
    fi
  done < <(awk "$log_awk"'
    index($0, "GRPC AC PUT ") {
      split(after("GRPC AC PUT "), field, " ")
      if (field[2] == "OK" && hex64(field[1])) wrote[field[1]] = 1
      next
    }
    # GRPC AC GET <hash> OK, or GRPC AC GET NODEPSCHECK <hash> OK.
    index($0, "GRPC AC GET ") {
      n = split(after("GRPC AC GET "), field, " ")
      if (n >= 2 && field[n] == "OK" && hex64(field[n - 1])) served[field[n - 1]] = 1
    }
    END { for (key in served) if (!(key in wrote)) print key }
  ' "$log")
  # grep -l exits 1 when no entry names testlogs/, and xargs then 123: the count is still whole.
  if [ "${#found[@]}" -gt 0 ]; then
    test=$(printf '%s\0' "${found[@]}" | xargs -0 grep -laF testlogs/ -- | wc -l) || true
  fi
  echo "$((${#found[@]} - test)) $((test)) $unread"
}

# Prints three counts of what the job downloaded from the bucket, from bazel-remote's log and its
# own directory: downloads, its S3 DOWNLOAD lines that end OK, each one GET of the object the line
# names; bytes, the sizes of those objects summed, since bazel-remote keeps each object it
# downloaded in its directory byte for byte, under a name that starts with its hash and a hyphen (a
# CAS blob at cas.v2/<first two digits>/<hash>-<size>-<random>, an action cache entry at
# ac.v2/<first two digits>/<hash>-<random>); and unread, the downloads whose object is no longer in
# the directory to size. One find lists the directory, since a job can download thousands of
# objects. The size is the one the directory holds at the drain, so two cases miscount: an action
# cache entry that a later write of the job replaced counts at the replacement's size, and bazel-remote
# logs OK before it reads the body, so a download whose copy failed counts at the size a later
# fetch of that key stored. The bucket's bill is the measure; this line is the job's estimate.
# It prints no line of the log: they name the bucket.
drain_downloads() {
  awk "$log_awk"'
    # The listing: <path under the directory> <size in bytes>.
    FILENAME == ARGV[1] {
      n = split($1, part, "/")
      hash = substr(part[n], 1, 64)
      if (n != 3 || !hex64(hash) || substr(part[n], 65, 1) != "-") next
      if (part[1] == "cas.v2") size["cas:" hash] = $2
      else if (part[1] == "ac.v2") size["ac:" hash] = $2
      next
    }
    index($0, "S3 DOWNLOAD ") {
      split(after("S3 DOWNLOAD "), field, " ")
      key = object(field[2])
      if (key == "" || field[3] != "OK") next
      downloads++
      if (key in size) bytes += size[key]
      else unread++
    }
    END { printf "%d %.0f %d\n", downloads, bytes, unread }
  ' <(find "$2" -type f -printf '%P %s\n' 2>/dev/null) "$1"
}

cache_health() {
  local state=$1 status reasons
  shift
  case "$state" in
    0) ;;
    1) status=degraded ;;
    2) status='health unknown' ;;
  esac
  if [ "$state" != 0 ]; then
    printf -v reasons '%s; ' "$@"
    reasons=${reasons%; }
    printf '::warning::setup-bazel: remote cache %s: %s. Do not use this run as a cache baseline.\n' "$status" "$reasons"
    if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
      printf '### Remote cache %s\n\n%s. The build and test verdict is separate from cache reuse.\n' "$status" "$reasons" >>"$GITHUB_STEP_SUMMARY"
    fi
  elif [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### Remote cache\n\nNo backend failure observed. Read the complete Bazel event stream for cache hits.\n' >>"$GITHUB_STEP_SUMMARY"
  fi
  printf 'setup-bazel remote-cache-degraded=%s\n' "$state"
}

backend_health_counts() {
  awk "$log_awk"'
    /(^|[[:space:]])S3 ([A-Z]+([[:space:]]|$)|$)/ {
      split(after("S3 "), field, " ")
      key = object(field[3])
      if (key == "" || field[4] == "" ||
          field[1] !~ /^(DOWNLOAD|CONTAINS|UPLOAD|COMPOSE)$/) {
        malformed++
        next
      }
      if (field[1] == "CONTAINS") {
        # s3proxy.Contains prints NOT FOUND for every StatObject error, not just a cache miss.
        if (field[4] == "OK") observed++
        else unresolved[key] = 1
      } else if (field[1] == "DOWNLOAD" || field[1] == "UPLOAD") {
        delete unresolved[key]
        if (field[4] == "OK" || (field[1] == "DOWNLOAD" && field[4] == "NOT" && field[5] == "FOUND")) observed++
        else failed++
      }
    }
    END {
      for (key in unresolved) ambiguous++
      print observed + 0, failed + 0, ambiguous + 0, malformed + 0
    }
  ' "$1"
}

# Waits for the uploads the job's bazel-remote has queued, for at most BAZEL_REMOTE_DRAIN_SECONDS
# (60 by default): the runner ends bazel-remote with the job, and an upload still queued then is
# lost. At the bound, or once bazel-remote is gone, it warns with the counts of the uploads it
# could not show finished, of those that failed (a write the bucket refused) and of
# those bazel-remote dropped, and still succeeds: a lost upload costs a later run a cache miss,
# never a wrong result. Then it prints the job's uploads as one line,
# `setup-bazel remote-cache-uploads: accepted=<n> stored=<n> pending=<n> failed=<n> dropped=<n>`,
# the job's remote hits (drain_hits) as another,
# `setup-bazel remote-cache-hits: build=<n> test=<n> unread=<n>`, and what it downloaded from the
# bucket (drain_downloads) as a third,
# `setup-bazel remote-cache-s3-downloads: downloads=<n> bytes=<n> unread=<n>`. A job with no
# bazel-remote of its own has nothing to wait for, no uploads, no hits and no downloads.
drain() {
  require RUNNER_TEMP
  local seconds=${BAZEL_REMOTE_DRAIN_SECONDS:-60} log="$RUNNER_TEMP/bazel-remote.log"
  local pid stamp deadline counts pending=0 failed=0 dropped=0 accepted=0 stored=0 waited=false
  local alive build test unread downloads bytes
  local backend_requests request_failures ambiguous_stats malformed_records log_end invocation
  local -a reasons=()
  [[ $seconds =~ ^[0-9]+$ ]] ||
    fail "BAZEL_REMOTE_DRAIN_SECONDS is '$seconds', not a whole number of seconds"
  seconds=$((10#$seconds))
  if [ ! -r "$RUNNER_TEMP/bazel-remote.pid" ] || [ ! -r "$log" ]; then
    cache_health 2 "the cache process record or log is missing"
    return
  fi
  read -r pid stamp < "$RUNNER_TEMP/bazel-remote.pid"
  deadline=$((SECONDS + seconds))
  while :; do
    # Liveness first, then the count: once bazel-remote is gone, the count reads every line it
    # wrote before it ended, and no upload it still had queued can finish.
    alive=true
    owned "$pid" "$stamp" || alive=false
    counts=$(drain_counts "$log")
    read -r pending failed dropped accepted stored <<< "$counts"
    [ "$pending" -gt 0 ] || break
    [ "$alive" = true ] || break
    [ "$SECONDS" -lt "$deadline" ] || break
    waited=true
    sleep 0.2
  done
  if [ "$pending" -gt 0 ] || [ "$failed" -gt 0 ] || [ "$dropped" -gt 0 ]; then
    reasons+=("upload drain: $pending unfinished within ${seconds}s, $failed failed, $dropped dropped")
  elif [ "$waited" = true ]; then
    echo "setup-bazel: remote cache drain: every queued upload is stored"
  fi
  [ "$alive" = true ] || reasons+=("the cache process stopped")
  counts=$(backend_health_counts "$log")
  read -r backend_requests request_failures ambiguous_stats malformed_records <<< "$counts"
  if [ "$request_failures" -gt 0 ]; then
    reasons+=("$request_failures backend request failure(s)")
  fi
  for invocation in "$RUNNER_TEMP/bazel-build.log" "$RUNNER_TEMP/bazel-test.log"; do
    if [ -f "$invocation" ] && grep -Fq 'WARNING: Remote Cache:' "$invocation"; then
      reasons+=("Bazel reported a cache failure in ${invocation##*/}")
    fi
  done
  echo "setup-bazel remote-cache-uploads: accepted=$accepted stored=$stored pending=$pending failed=$failed dropped=$dropped"
  counts=$(drain_hits "$log" "$RUNNER_TEMP/bazel-remote")
  read -r build test unread <<< "$counts"
  echo "setup-bazel remote-cache-hits: build=$build test=$test unread=$unread"
  counts=$(drain_downloads "$log" "$RUNNER_TEMP/bazel-remote")
  read -r downloads bytes unread <<< "$counts"
  echo "setup-bazel remote-cache-s3-downloads: downloads=$downloads bytes=$bytes unread=$unread"
  if ! log_end=$(tail -c 1 -- "$log" && printf .) ||
     [[ $log_end != . && $log_end != $'\n.' ]] ||
     ((malformed_records > 0)); then
    cache_health 2 "the backend log contains an unreadable or unfinished record" "${reasons[@]}"
  elif ((${#reasons[@]} > 0)); then
    cache_health 1 "${reasons[@]}"
  elif ((ambiguous_stats > 0)); then
    cache_health 2 "$ambiguous_stats object lookup(s) could be a miss or a backend failure"
  elif ((backend_requests == 0)); then
    cache_health 2 "the backend log shows no verified request"
  else
    cache_health 0
  fi
}

verb=${1:-}
case "$verb" in
  decide) [ "$#" -eq 1 ] || usage; decide ;;
  start) [ "$#" -eq 3 ] || usage; start "$2" "$3" ;;
  drain) [ "$#" -eq 1 ] || usage; drain ;;
  stop) [ "$#" -eq 1 ] || usage; stop ;;
  *) usage ;;
esac
