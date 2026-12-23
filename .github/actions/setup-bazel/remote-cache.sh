#!/usr/bin/env bash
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
      echo "use=true" >> "$GITHUB_OUTPUT"
      return
      ;;
    4) echo "setup-bazel: no remote cache: the four R2 settings are empty" ;;
    *) echo "::warning::setup-bazel: the R2 cache needs ${empty[*]} as well, so this job does not use it" ;;
  esac
  echo "use=false" >> "$GITHUB_OUTPUT"
}

answers() {
  (exec 3<>"/dev/tcp/${1%:*}/${1##*:}") 2>/dev/null
}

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
  require BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS BAZEL_REMOTE_WAIT_SECONDS RUNNER_TEMP HOME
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
    echo "common --remote_max_connections=1"
    echo "common --remote_max_concurrency_per_connection=100"
  } >> "$HOME/.bazelrc"
  trap - EXIT
  echo "setup-bazel: remote cache bazel-remote $version at grpc://$grpc, read/write, to the R2 bucket over HTTPS, zstd storage"
}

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
  if [ "${#found[@]}" -gt 0 ]; then
    test=$(printf '%s\0' "${found[@]}" | xargs -0 grep -laF testlogs/ -- | wc -l) || true
  fi
  echo "$((${#found[@]} - test)) $((test)) $unread"
}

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

drain() {
  require RUNNER_TEMP
  local seconds=${BAZEL_REMOTE_DRAIN_SECONDS:-60} log="$RUNNER_TEMP/bazel-remote.log"
  local pid stamp deadline counts pending=0 failed=0 dropped=0 accepted=0 stored=0 waited=false
  local alive build test unread downloads bytes
  [[ $seconds =~ ^[0-9]+$ ]] ||
    fail "BAZEL_REMOTE_DRAIN_SECONDS is '$seconds', not a whole number of seconds"
  seconds=$((10#$seconds))
  if [ ! -f "$RUNNER_TEMP/bazel-remote.pid" ] || [ ! -f "$log" ]; then
    return 0
  fi
  read -r pid stamp < "$RUNNER_TEMP/bazel-remote.pid"
  deadline=$((SECONDS + seconds))
  while :; do
    alive=true
    owned "$pid" "$stamp" || alive=false
    counts=$(drain_counts "$log")
    read -r pending failed dropped accepted stored <<< "$counts"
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
  echo "setup-bazel remote-cache-uploads: accepted=$accepted stored=$stored pending=$pending failed=$failed dropped=$dropped"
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
  start) [ "$#" -eq 3 ] || usage; start "$2" "$3" ;;
  drain) [ "$#" -eq 1 ] || usage; drain ;;
  stop) [ "$#" -eq 1 ] || usage; stop ;;
  *) usage ;;
esac
