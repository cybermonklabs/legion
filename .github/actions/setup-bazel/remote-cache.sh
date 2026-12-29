#!/usr/bin/env bash
# Decide whether this job has the shared Bazel cache, point Bazel at it, and retain diagnostics
# and cleanup for a proxy an older setup started.
#
# The shared cache is a Bazel disk cache that .github/workflows/disk-cache.yaml writes on main and
# actions/cache restores here. A job that restored one builds against it; a job that did not builds
# as it does now. Nothing here writes to the Actions cache: ci.yaml's job sets `cache-mode: read`.
set -euo pipefail

usage() {
  echo "::error::usage: remote-cache.sh decide | start | drain | stop" >&2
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

# A restored cache holds Bazel's action results under ac/ and their blobs under cas/. An empty
# directory, or one the restore did not fill, is no cache: say so rather than pointing Bazel at it.
decide() {
  require GITHUB_OUTPUT
  local cache=${BAZEL_DISK_CACHE:-} matched=${BAZEL_DISK_CACHE_KEY:-}
  if [ -z "$cache" ]; then
    echo "setup-bazel: no shared cache: this job restores none"
    echo "use=false" >> "$GITHUB_OUTPUT"
    return
  fi
  if [ -z "$matched" ]; then
    echo "setup-bazel: no shared cache: the disk cache restore matched no entry"
    echo "use=false" >> "$GITHUB_OUTPUT"
    return
  fi
  if [ ! -d "$cache/ac" ] || [ ! -d "$cache/cas" ]; then
    echo "::warning::setup-bazel: the restore matched $matched, and $cache holds no ac and cas directory, so this job builds uncached" >&2
    echo "use=false" >> "$GITHUB_OUTPUT"
    return
  fi
  echo "setup-bazel: the shared Bazel cache is $matched, at $cache"
  echo "use=true" >> "$GITHUB_OUTPUT"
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

# Stop a process recorded by a previous setup.
stop() {
  require RUNNER_TEMP
  stop_one bazel-remote 5
}

cache_prefix() {
  if [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] && [[ "${GITHUB_REF_NAME:-}" == scratch/* ]]; then
    printf 'scratch\n'
  fi
}

# Point every Bazel command of this job at the restored cache. A locally executed action writes
# its result here too, which costs a local copy and serves a later command of the same job; the
# runner discards the directory when the job ends, and `cache-mode: read` keeps it from being
# saved. --experimental_remote_cache_eviction_retries is not set: nothing evicts a local
# directory while the job runs.
start() {
  require HOME BAZEL_DISK_CACHE
  [ -d "$BAZEL_DISK_CACHE/ac" ] && [ -d "$BAZEL_DISK_CACHE/cas" ] ||
    fail "$BAZEL_DISK_CACHE holds no ac and cas directory, so it is no Bazel disk cache"
  if grep -qF -- "--disk_cache=" "$HOME/.bazelrc" 2>/dev/null; then
    fail "$HOME/.bazelrc already names a disk cache: an earlier start in this job wrote one"
  fi
  printf 'common --disk_cache=%s\n' "$BAZEL_DISK_CACHE" >> "$HOME/.bazelrc"
  printf 'setup-bazel: Bazel reads and writes the disk cache at %s (%s action results)\n' \
    "$BAZEL_DISK_CACHE" "$(find "$BAZEL_DISK_CACHE/ac" -type f | wc -l)"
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

report() {
  local seconds=${BAZEL_REMOTE_SIZE_SECONDS:-10} log="$RUNNER_TEMP/bazel-remote.log" level="" refused size
  [ -r "$log" ] || return 0
  refused=$(grep -cF "is larger than the cache's maximum size" "$log") || true
  if [ "$refused" -gt 0 ]; then level=::warning::; fi
  echo "${level}setup-bazel: calls bazel-remote refused because --max_size left no room: $refused"
  size=$(timeout "$seconds" du -sm -- "$RUNNER_TEMP/bazel-remote" 2>/dev/null | cut -f1) || true
  if [ -n "$size" ]; then size+=" MiB"; fi
  echo "setup-bazel: bazel-remote's folder: ${size:-not measured}"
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
  start) [ "$#" -eq 1 ] || usage; start ;;
  drain) [ "$#" -eq 1 ] || usage; drain; report ;;
  capture) [ "$#" -eq 1 ] || usage; capture ;;
  stop) [ "$#" -eq 1 ] || usage; stop ;;
  *) usage ;;
esac
