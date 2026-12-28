#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cache="$script_dir/../actions/setup-bazel/remote-cache.sh"
work=$(realpath "$(mktemp -d)")

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export RUNNER_TEMP="$work/temp" HOME="$work/home" GITHUB_WORKSPACE="$work/workspace"
export LEGION_CACHE_R2_ENDPOINT=endpoint.example LEGION_CACHE_R2_BUCKET=private-bucket
export LEGION_CACHE_R2_ACCESS_KEY_ID=example LEGION_CACHE_R2_SECRET_ACCESS_KEY=example
export BAZEL_REMOTE_WAIT_SECONDS=20
export GITHUB_RUN_ID=12 GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=ci
unset XDG_CACHE_HOME GITHUB_REF_NAME GITHUB_EVENT_NAME
mkdir -p "$RUNNER_TEMP" "$HOME" "$GITHUB_WORKSPACE/source" "$work/bin"
trap 'bash "$cache" stop; rm -rf "$work"' EXIT

read -r BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS < <(python3 - <<'PY'
import socket

sockets = [socket.create_server(("127.0.0.1", 0)) for _ in range(2)]
print(*(f"127.0.0.1:{s.getsockname()[1]}" for s in sockets))
PY
)
export BAZEL_REMOTE_GRPC_ADDRESS BAZEL_REMOTE_HTTP_ADDRESS

cat > "$work/bazel-remote" <<'PY'
#!/usr/bin/env python3
import os
import socket
import sys
import time

flags = dict(argument[2:].split("=", 1) for argument in sys.argv[1:])
os.makedirs(flags["dir"])
addresses = [flags[name].rsplit(":", 1) for name in ("grpc_address", "http_address")]
listeners = [socket.create_server((host, int(port))) for host, port in addresses]
time.sleep(300)
PY
chmod +x "$work/bazel-remote"

fill() {
  mkdir -p "$1"
  head -c "$(($2 << 20))" /dev/zero > "$1/file"
}

size_of() {
  local size
  size=$(du -sm -- "$1")
  printf '%s MiB\n' "${size%%[[:space:]]*}"
}

drain() {
  status=0
  SECONDS=0
  output=$(bash "$cache" "${1:-drain}" 2>&1) || status=$?
  took=$SECONDS
}

says() { is "$(grep -cF -- "$1" <<< "$output" || true)" "${2:-1}"; }

bash "$cache" start "$work/bazel-remote" 2.6.4
log="$RUNNER_TEMP/bazel-remote.log"
proxy="$RUNNER_TEMP/bazel-remote"
build="$HOME/.cache/bazel/_bazel_$(id -un)/$(printf %s "$GITHUB_WORKSPACE/source" | md5sum | cut -c1-32)"
comparison="$RUNNER_TEMP/bazel-diff.x1/base-output"
refusals="setup-bazel: calls bazel-remote refused because --max_size left no room:"

fill "$proxy" 1
drain
check "drain passes when the job has neither output base" "$(is "$status" 0)"
check "drain says that no call was refused" "$(is "$(grep refused <<< "$output")" "$refusals 0")"
check "drain gives the proxy folder's size once" "$(says "bazel-remote's folder: $(size_of "$proxy")")"
check "drain says that the build's output base is absent" "$(says "the build's Bazel output base: absent")"
check "drain says that the comparison's output base is absent" "$(says "the comparison's Bazel output base: absent")"

fill "$build" 3
fill "$comparison" 5
hash=$(printf 'a%.0s' {1..64})
printf '2026/12/28 10:00:00 GRPC BYTESTREAM WRITE COMPLETED: uploads/u/blobs/%s/7\n' "$hash" >> "$log"
(
  sleep 2
  fill "$proxy/later" 7
  printf '2026/12/28 10:00:02 S3 UPLOAD %s cas.v2/aa/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$hash" >> "$log"
) &
drain
wait
check "drain waits for an upload whose blob the folder no longer holds, and then reads the sizes" \
  "$(says "bazel-remote's folder: $(size_of "$proxy")")"
check "drain gives the size of the build's output base once" "$(says "the build's Bazel output base: $(size_of "$build")")"
check "drain gives the size of the comparison's output base once" \
  "$(says "the comparison's Bazel output base: $(size_of "$comparison")")"
check "drain prints four lines" "$(is "$(wc -l <<< "$output")" 4)"
check "drain does not name the bucket" "$(says "$LEGION_CACHE_R2_BUCKET" 0)"

rmdir "$GITHUB_WORKSPACE/source"
build="$HOME/.cache/bazel/_bazel_$(id -un)/$(printf %s "$GITHUB_WORKSPACE" | md5sum | cut -c1-32)"
fill "$build" 2
drain
check "a job that builds in the workspace itself gets that output base's size" \
  "$(says "the build's Bazel output base: $(size_of "$build")")"

for verb in READ WRITE; do
  printf "2026/12/28 10:00:03 GRPC BYTESTREAM %s FAILED: %s The item (9) + reserved space (8) is larger than the cache's maximum size (6).\n" \
    "$verb" "$hash" >> "$log"
done
drain
check "drain passes after a refusal" "$(is "$status" 0)"
check "drain warns of the refused calls" "$(is "$(grep refused <<< "$output")" "::warning::$refusals 2")"

drain capture
check "capture passes" "$(is "$status" 0)"
check "capture prints no size, so a job prints each once" "$(says MiB 0)"

printf '#!/bin/sh\nexec sleep 60\n' > "$work/bin/du"
chmod +x "$work/bin/du"
BAZEL_REMOTE_SIZE_SECONDS=1 PATH="$work/bin:$PATH" drain
check "drain passes when a size takes too long" "$(is "$status" 0)"
check "drain gives up at its time limit" "$([ "$took" -lt 10 ] && echo true || echo false)"
check "drain says which sizes it did not read" "$(says 'not measured within 1 s' 3)"

summary "remote-cache"
