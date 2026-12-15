#!/usr/bin/env bash
# setup-bazel's remote cache: whether a job uses it and which bucket, the sign-in's outcome, and the
# bazel-remote process the job owns.
# decide writes use=true/false to GITHUB_OUTPUT, and with use=true backend=r2 or backend=aws, the
# bucket the job uses; signed-in writes use=true/false. start takes the verified bazel-remote binary
# and its version (start-bazel-remote.sh fetches it), and starts it reading and writing that bucket
# straight over HTTPS. drain, which .github/actions/remote-cache-drain runs at the job's end, waits
# a bounded time for the uploads bazel-remote has queued, and counts the job's remote hits and the
# bytes it downloaded from the bucket. stop ends the process start owns: it is start's cleanup when
# a start fails, and the tests call it as a verb; no workflow step runs it.
#
# In a job that builds or tests (`restore-cache` is not 'false'), the action reads and writes the
# remote cache when the run is not from a fork: in R2 when its four R2 inputs (`cache-r2-endpoint`,
# `cache-r2-bucket`, `cache-r2-access-key-id` and `cache-r2-secret-access-key`) are all set, else in
# S3 when its three S3 inputs (`cache-bucket`, `cache-region` and `cache-role`) are set. For S3 it
# signs in with the job's OIDC token and exports neither the region nor the session's credentials to
# the job's environment; R2 takes its key from the inputs. It then starts bazel-remote, which Bazel
# reads and writes on 127.0.0.1:9092 and which reads and writes the bucket straight over HTTPS,
# keeping CAS blobs zstd-compressed in R2 and uncompressed in S3. Bazel uploads what each action it
# runs makes; bazel-remote queues it and sends it to the bucket in the background. Bazel keeps up to
# 64 actions in flight (home-rc.sh), so it can look up many cached results and prefetch inputs for
# waiting actions at once, outside the local CPU budget. Each blob read has a 120-second deadline,
# and retryable failures count toward the circuit breaker. Only three jobs with relatively small
# downloads were measured (.github/ci-notes/ci-caches.md#how-many-actions-bazel-runs-at-once). At
# the job's end, pass or fail, a post step waits a bounded time for that queue and prints the job's
# remote cache hits and the bytes it downloaded from the bucket
# (.github/actions/remote-cache-drain). A fork or a missing input starts no cache and fails
# nothing: the job runs its requested targets uncached. A sign-in that fails fails setup. The S3
# session's credentials reach only the start step and bazel-remote; the R2 key reaches the cache
# decision, the start step and bazel-remote. A cache lookup that misses or fails runs the action on
# the runner; an output of a cache hit that a later action needs and cannot download is recovered
# by action rewinding where configured. An unrecoverable loss fails the command
# (.github/ci-notes/ci-caches.md#the-remote-cache).
set -euo pipefail

usage() {
  echo "::error::usage: remote-cache.sh decide | signed-in | start <bazel-remote> <version> | drain | stop" >&2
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

# Every run of this repository that builds or tests uses the cache, with one credential: the S3
# role's trust admits every event and ref of this repository (deploy/aws/ci-cache/Pulumi.yaml), and
# the one R2 key reads and writes the R2 bucket, so no list of refs is kept here. A fork's run gets
# no secret, and runs uncached. All four R2 settings choose R2; else the three S3 settings choose S3.
decide() {
  require GITHUB_OUTPUT REPOSITORY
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
  local name
  local -a empty=()
  for name in LEGION_CACHE_R2_ENDPOINT LEGION_CACHE_R2_BUCKET LEGION_CACHE_R2_ACCESS_KEY_ID \
    LEGION_CACHE_R2_SECRET_ACCESS_KEY; do
    [ -n "${!name:-}" ] || empty+=("$name")
  done
  case "${#empty[@]}" in
    0)
      printf 'use=true\nbackend=r2\n' >> "$GITHUB_OUTPUT"
      return
      ;;
    4) ;;
    *) echo "::warning::setup-bazel: the R2 cache needs ${empty[*]} as well, so this job does not use it" ;;
  esac
  for name in LEGION_CACHE_BUCKET LEGION_CACHE_REGION LEGION_CACHE_ROLE; do
    if [ -z "${!name:-}" ]; then
      echo "setup-bazel: no remote cache: $name is empty"
      echo "use=false" >> "$GITHUB_OUTPUT"
      return
    fi
  done
  printf 'use=true\nbackend=aws\n' >> "$GITHUB_OUTPUT"
}

# The outcome is the credential action's own, never the decision's. A sign-in that did not
# succeed fails setup.
signed_in() {
  require GITHUB_OUTPUT SIGN_IN_OUTCOME
  if [ "$SIGN_IN_OUTCOME" = success ]; then
    echo "use=true" >> "$GITHUB_OUTPUT"
    return
  fi
  echo "use=false" >> "$GITHUB_OUTPUT"
  fail "remote cache sign-in failed"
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
  local endpoint bucket region storage key secret token
  require BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS BAZEL_REMOTE_WAIT_SECONDS RUNNER_TEMP HOME
  # The bucket the decision chose. S3 keeps the uncompressed form its entries already have, under
  # cas/. R2 takes zstd-compressed CAS blobs, under cas.v2/, a fraction of the bytes each one costs
  # to store and to download; its one key reads and writes, with no session token.
  case "${LEGION_CACHE_BACKEND:-}" in
    r2)
      require LEGION_CACHE_R2_ENDPOINT LEGION_CACHE_R2_BUCKET LEGION_CACHE_R2_ACCESS_KEY_ID \
        LEGION_CACHE_R2_SECRET_ACCESS_KEY
      endpoint=$LEGION_CACHE_R2_ENDPOINT bucket=$LEGION_CACHE_R2_BUCKET region=auto storage=zstd
      key=$LEGION_CACHE_R2_ACCESS_KEY_ID secret=$LEGION_CACHE_R2_SECRET_ACCESS_KEY token=
      ;;
    aws)
      require LEGION_CACHE_BUCKET LEGION_CACHE_REGION AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY \
        AWS_SESSION_TOKEN
      endpoint=s3.us-east-1.amazonaws.com bucket=$LEGION_CACHE_BUCKET region=$LEGION_CACHE_REGION
      storage=uncompressed key=$AWS_ACCESS_KEY_ID secret=$AWS_SECRET_ACCESS_KEY token=$AWS_SESSION_TOKEN
      ;;
    *) fail "LEGION_CACHE_BACKEND is '${LEGION_CACHE_BACKEND:-}', not r2 or aws" ;;
  esac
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
  # bazel-remote's S3 client sends each request over HTTPS to the host it builds from the endpoint
  # (minio-go's dual-stack host for an Amazon endpoint; the endpoint's own host, bucket in the path,
  # for R2), signed for the region (R2's is auto), with no proxy between. It reads the key from its
  # environment, never from its command line. bazel-remote keeps each blob Bazel writes in its --dir
  # and queues it for the bucket; 16 uploaders send the queue in the background. Its check of an
  # action result's outputs stays on (its default; no --disable_grpc_ac_deps_check): it serves a
  # result only when every output blob the result names is in its --dir or the bucket, and answers
  # any other lookup as a miss.
  # Never print its log: its lines name the bucket.
  BAZEL_REMOTE_S3_ACCESS_KEY_ID="$key" \
    BAZEL_REMOTE_S3_SECRET_ACCESS_KEY="$secret" \
    BAZEL_REMOTE_S3_SESSION_TOKEN="$token" \
    nohup "$binary" \
      --dir="$RUNNER_TEMP/bazel-remote" --max_size=20 --storage_mode="$storage" \
      --grpc_address="$grpc" --http_address="$http" --num_uploaders=16 \
      --s3.auth_method=access_key --s3.region="$region" \
      --s3.bucket="$bucket" --s3.endpoint="$endpoint" --s3.prefix="$prefix" \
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
  # - A hit downloads only what Bazel's default --remote_download_outputs=toplevel and the regex
  #   below ask for: top-level outputs, since steps run binaries a `bazel build` made, and each
  #   test's testlogs, which the job's steps read from the runner.
  #   Every other output stays in the cache until an action that runs here needs it as an input.
  #   If that download fails, AbstractActionInputPrefetcher reports the input lost, and
  #   bazel/rc/ci.bazelrc's build:ci --rewind_lost_inputs runs the actions that make it again inside
  #   the same command; a test leg's ordinary run turns off Bazel's restart of the whole command
  #   (--experimental_remote_cache_eviction_retries=0), which would truncate its BEP file
  #   (.github/scripts/ci-leg.sh ordinary). A loss rewinding cannot recover still fails the job.
  # Each remote call has --remote_timeout as its deadline, and the read of one blob is one call
  # (GrpcCacheClient.bsAsyncStub): the largest test link input is about 643 MiB
  # (//packages/envoy/infra/host:host_test's GoLink), which a runner reads in about 15 s at the
  # 40-50 MiB/s its job logs show for one blob, so 120 s leaves room for a read several times
  # slower. A failed read retries from the bytes it has (--remote_retries), and each retryable
  # failed call counts toward the failure circuit breaker, which bounds what a failing cache costs:
  # once at least 10 remote calls were made in a 60-second window and more than 10 percent of them
  # failed, Bazel rejects every later remote call of the command.
  {
    echo "common --remote_cache=grpc://$grpc"
    echo "common --remote_upload_local_results=true"
    echo "common --remote_download_regex=.*testlogs/.*"
    echo "common --remote_local_fallback"
    echo "common --incompatible_remote_local_fallback_for_remote_cache"
    echo "common --remote_timeout=120s"
    echo "common --remote_retries=3"
    echo "common --remote_retry_max_delay=1s"
    echo "common --experimental_circuit_breaker_strategy=failure"
    echo "common --experimental_remote_failure_rate_threshold=10"
    echo "common --experimental_remote_failure_window_interval=60s"
    echo "common --experimental_remote_min_call_count_to_compute_failure_rate=10"
  } >> "$HOME/.bazelrc"
  trap - EXIT
  echo "setup-bazel: remote cache bazel-remote $version at grpc://$grpc, read/write, to the $LEGION_CACHE_BACKEND bucket over HTTPS, $storage storage"
}

# The awk functions drain_counts, drain_hits and drain_downloads share, put before each one's
# program: hex64(s), whether s is 64 lowercase hex digits, a SHA-256 digest as bazel-remote's log
# prints it; after(marker), the rest of the line after the first marker in it; and object(key),
# kind:hash of an object key bazel-remote's S3 client names,
# [<prefix>/]<ac, cas or cas.v2>/<first two digits of hash>/<hash>, with kind ac or cas: a CAS
# blob's key starts cas/ in uncompressed storage mode and cas.v2/ in zstd storage mode.
# shellcheck disable=SC2016 # $0 is awk's line, which awk expands, not the shell
readonly log_awk='
  function hex64(s) { return length(s) == 64 && s !~ /[^0-9a-f]/ }
  function after(marker) { return substr($0, index($0, marker) + length(marker)) }
  function object(key,    part, n) {
    n = split(key, part, "/")
    if (n < 3 || !hex64(part[n]) || substr(part[n], 1, 2) != part[n - 1]) return ""
    if (part[n - 2] == "ac") return "ac:" part[n]
    if (part[n - 2] == "cas" || part[n - 2] == "cas.v2") return "cas:" part[n]
    return ""
  }
'

# Prints three counts from bazel-remote's log: the uploads it accepted and has not shown finished,
# less those it dropped; those whose every finished upload failed; and those it dropped because
# its upload queue was full. An accepted upload is a blob Bazel wrote (a ByteStream write, a CAS put
# or an action cache put) other than the empty blob in the CAS, which bazel-remote never sends. An S3 UPLOAD
# line for its key shows it finished, with OK or the error that failed it, and an S3 DOWNLOAD that
# found it in the bucket shows it there. A drop names no blob, so the drops are taken off as a
# count: a blob dropped twice is taken off twice, which can end the wait before another blob's
# upload finishes, and bazel-remote drops only once max_queued_uploads (1,000,000, its default,
# which start keeps) uploads are queued. It prints no line of the log: they name the bucket.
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
        if (!(key in complete)) missing++
        else if (!(key in stored)) failed++
      }
      pending = missing > dropped ? missing - dropped : 0
      print pending + 0, failed + 0, dropped + 0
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
# CAS blob at cas.v2/<first two digits>/<hash>-<random>.v1 in uncompressed storage mode and
# cas.v2/<first two digits>/<hash>-<size>-<random> in zstd storage mode, an action cache entry at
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

# Waits for the uploads the job's bazel-remote has queued, for at most BAZEL_REMOTE_DRAIN_SECONDS
# (60 by default): the runner ends bazel-remote with the job, and an upload still queued then is
# lost. At the bound, or once bazel-remote is gone, it warns with the counts of the uploads it
# could not show finished, of those that failed (an expired session's or a refused write's) and of
# those bazel-remote dropped, and still succeeds: a lost upload costs a later run a cache miss,
# never a wrong result. Then it prints the job's remote hits (drain_hits) as one line,
# `setup-bazel remote-cache-hits: build=<n> test=<n> unread=<n>`, and what it downloaded from the
# bucket (drain_downloads) as another,
# `setup-bazel remote-cache-s3-downloads: downloads=<n> bytes=<n> unread=<n>`. A job with no
# bazel-remote of its own has nothing to wait for, no hits and no downloads.
drain() {
  require RUNNER_TEMP
  local seconds=${BAZEL_REMOTE_DRAIN_SECONDS:-60} log="$RUNNER_TEMP/bazel-remote.log"
  local pid stamp deadline counts pending=0 failed=0 dropped=0 waited=false alive build test unread
  local downloads bytes
  [[ $seconds =~ ^[0-9]+$ ]] ||
    fail "BAZEL_REMOTE_DRAIN_SECONDS is '$seconds', not a whole number of seconds"
  seconds=$((10#$seconds))
  if [ ! -f "$RUNNER_TEMP/bazel-remote.pid" ] || [ ! -f "$log" ]; then
    return 0
  fi
  read -r pid stamp < "$RUNNER_TEMP/bazel-remote.pid"
  deadline=$((SECONDS + seconds))
  while :; do
    # Liveness first, then the count: once bazel-remote is gone, the count reads every line it
    # wrote before it ended, and no upload it still had queued can finish.
    alive=true
    owned "$pid" "$stamp" || alive=false
    counts=$(drain_counts "$log")
    read -r pending failed dropped <<< "$counts"
    [ "$pending" -gt 0 ] || break
    if [ "$alive" = false ]; then
      echo "setup-bazel: bazel-remote no longer runs, so no upload it still had queued can finish"
      break
    fi
    [ "$SECONDS" -lt "$deadline" ] || break
    waited=true
    sleep 0.2
  done
  if [ "$pending" -gt 0 ] || [ "$failed" -gt 0 ] || [ "$dropped" -gt 0 ]; then
    echo "::warning::setup-bazel: remote cache drain ended with $pending upload(s) not shown finished within ${seconds}s, $failed failed and $dropped dropped (queue full)"
  elif [ "$waited" = true ]; then
    echo "setup-bazel: remote cache drain: every queued upload is stored"
  fi
  counts=$(drain_hits "$log" "$RUNNER_TEMP/bazel-remote")
  read -r build test unread <<< "$counts"
  echo "setup-bazel remote-cache-hits: build=$build test=$test unread=$unread"
  counts=$(drain_downloads "$log" "$RUNNER_TEMP/bazel-remote")
  read -r downloads bytes unread <<< "$counts"
  echo "setup-bazel remote-cache-s3-downloads: downloads=$downloads bytes=$bytes unread=$unread"
}

verb=${1:-}
case "$verb" in
  decide) [ "$#" -eq 1 ] || usage; decide ;;
  signed-in) [ "$#" -eq 1 ] || usage; signed_in ;;
  start) [ "$#" -eq 3 ] || usage; start "$2" "$3" ;;
  drain) [ "$#" -eq 1 ] || usage; drain ;;
  stop) [ "$#" -eq 1 ] || usage; stop ;;
  *) usage ;;
esac
