#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cache=${CACHE_HELPER_UNDER_TEST:-"$script_dir/../actions/setup-bazel/remote-cache.sh"}
work=$(realpath "$(mktemp -d)")

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export RUNNER_TEMP="$work/temp" HOME="$work/home"
export BUILDS=true HEAD_REPOSITORY=example/legion REPOSITORY=example/legion ACTOR=example
export GITHUB_OUTPUT="$work/github-output"
export BAZEL_REMOTE_WAIT_SECONDS=2
export BAZEL_REMOTE_GRPC_ADDRESS=127.0.0.1:0 BAZEL_REMOTE_HTTP_ADDRESS=127.0.0.1:0
export GITHUB_RUN_ID=12 GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=ci
unset GITHUB_REF_NAME GITHUB_EVENT_NAME
mkdir -p "$RUNNER_TEMP" "$HOME"
trap 'RUNNER_TEMP="$work/temp" bash "$cache" stop; rm -rf "$work"' EXIT

cat > "$work/bazel-remote" <<'SH'
#!/bin/sh
: > "$RUNNER_TEMP/proxy-started"
SH
chmod +x "$work/bazel-remote"

fill() {
  mkdir -p "$1"
  head -c "$(($2 << 20))" /dev/zero > "$1/file"
}

folder_line() {
  local size
  size=$(du -sm -- "$proxy")
  printf "setup-bazel: bazel-remote's folder: %s MiB\n" "${size%%[[:space:]]*}"
}

drain() {
  status=0
  output=$(bash "$cache" "${1:-drain}" 2>&1) || status=$?
}

disk="$work/disk-cache"

decide_with() {
  : > "$GITHUB_OUTPUT"
  BAZEL_DISK_CACHE=${1-} BAZEL_DISK_CACHE_KEY=${2-} bash "$cache" decide
}

decide_with "" ""
check "a job that restores no disk cache goes local" "$(is "$(cat "$GITHUB_OUTPUT")" "use=false")"

decide_with "$disk" ""
check "a restore that matched no entry goes local" "$(is "$(cat "$GITHUB_OUTPUT")" "use=false")"

mkdir -p "$disk"
decide_with "$disk" bazel-disk-Linux-X64-abc
check "a matched key whose directory holds no cache goes local" \
  "$(is "$(cat "$GITHUB_OUTPUT")" "use=false")"

mkdir -p "$disk/ac/aa" "$disk/cas/aa"
: > "$disk/ac/aa/$(printf 'a%.0s' {1..64})"
decide_with "$disk" bazel-disk-Linux-X64-abc
check "a matched key with a restored cache uses it" "$(is "$(cat "$GITHUB_OUTPUT")" "use=true")"

: > "$HOME/.bazelrc"
status=0
BAZEL_DISK_CACHE="$disk" bash "$cache" start || status=$?
check "start passes with a restored cache" "$(is "$status" 0)"
check "start points Bazel at the cache" \
  "$(is "$(cat "$HOME/.bazelrc")" "common --disk_cache=$disk")"
status=0
output=$(BAZEL_DISK_CACHE="$disk" bash "$cache" start 2>&1) || status=$?
check "a second start in one job is refused" "$(is "$status" 1)"
check "and says why" "$(contains "$output" 'already names a disk cache')"
: > "$HOME/.bazelrc"
status=0
output=$(BAZEL_DISK_CACHE="$work/not-a-cache" bash "$cache" start 2>&1) || status=$?
check "start is refused where no cache was restored" "$(is "$status" 1)"
check "and names the directory" "$(contains "$output" 'holds no ac and cas directory')"
check "and writes no rc line" "$(is "$(cat "$HOME/.bazelrc")" "")"
status=0
bash "$cache" start extra || status=$?
check "start takes no argument" "$(is "$status" 2)"
bash "$cache" stop

# Retained drain diagnostics operate on process state from an older setup.
sleep 300 </dev/null >/dev/null 2>&1 &
pid=$!
read -r stat < "/proc/$pid/stat"
read -r -a fields <<< "${stat##*) }"
printf '%s %s\n' "$pid" "${fields[19]}" > "$RUNNER_TEMP/bazel-remote.pid"
log="$RUNNER_TEMP/bazel-remote.log"
: > "$log"
proxy="$RUNNER_TEMP/bazel-remote"
refusals="setup-bazel: calls bazel-remote refused because --max_size left no room:"

fill "$proxy" 1
drain
check "drain passes" "$(is "$status" 0)"
check "drain reports no refused call and the folder's size" "$(is "$output" "$refusals 0"$'\n'"$(folder_line)")"

hash=$(printf 'a%.0s' {1..64})
printf '2026/12/28 10:00:00 GRPC BYTESTREAM WRITE COMPLETED: uploads/u/blobs/%s/7\n' "$hash" >> "$log"
(
  sleep 2
  fill "$proxy/later" 7
  printf '2026/12/28 10:00:02 S3 UPLOAD %s cas.v2/aa/%s OK\n' private-bucket "$hash" >> "$log"
) &
upload_pid=$!
drain
wait "$upload_pid"
check "drain waits for a queued upload before it reports" "$(is "$output" "$refusals 0"$'\n'"$(folder_line)")"

for verb in READ WRITE; do
  printf "2026/12/28 10:00:03 GRPC BYTESTREAM %s FAILED: %s The item (3) + reserved space (4) is larger than the cache's maximum size (6).\n" \
    "$verb" "$hash" >> "$log"
done
drain
check "drain passes after a refused call" "$(is "$status" 0)"
check "drain warns of the refused calls" "$(is "$output" "::warning::$refusals 2"$'\n'"$(folder_line)")"

drain capture
check "capture passes" "$(is "$status" 0)"
check "capture leaves the report to drain" "$(is "$output" "")"

mkdir "$work/bin"
printf '#!/bin/sh\nexec sleep 60\n' > "$work/bin/du"
chmod +x "$work/bin/du"
SECONDS=0
BAZEL_REMOTE_SIZE_SECONDS=1 PATH="$work/bin:$PATH" drain
check "drain passes when the folder's size takes too long" "$(is "$status" 0)"
check "drain stops measuring at its time limit" "$([ "$SECONDS" -lt 10 ] && echo true || echo false)"
check "drain says that it did not measure the folder" \
  "$(is "$output" "::warning::$refusals 2"$'\n'"setup-bazel: bazel-remote's folder: not measured")"

RUNNER_TEMP="$work/no-proxy" drain
check "drain passes in a job with no proxy" "$(is "$status" 0)"
check "drain reports nothing in a job with no proxy" "$(is "$output" "")"

summary "remote-cache"
