#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cache=${CACHE_HELPER_UNDER_TEST:-"$script_dir/../actions/setup-bazel/remote-cache.sh"}
work=$(realpath "$(mktemp -d)")

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export RUNNER_TEMP="$work/temp" HOME="$work/home"
export LEGION_CACHE_R2_ENDPOINT=endpoint.example LEGION_CACHE_R2_BUCKET=private-bucket
export LEGION_CACHE_R2_ACCESS_KEY_ID=example LEGION_CACHE_R2_SECRET_ACCESS_KEY=example
export BUILDS=true REQUIRE_REMOTE_CACHE=true HEAD_REPOSITORY=example/legion REPOSITORY=example/legion ACTOR=example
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

bash "$cache" decide
check "a caller supplying all old inputs goes local" "$(is "$(cat "$GITHUB_OUTPUT")" "use=false")"
status=0
bash "$cache" start "$work/bazel-remote" 2.6.4 || status=$?
check "an explicit old start is refused" "$(is "$status" 1)"
check "the old proxy was never launched" "$([ ! -e "$RUNNER_TEMP/proxy-started" ] && echo true || echo false)"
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
  printf '2026/12/28 10:00:02 S3 UPLOAD %s cas.v2/aa/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$hash" >> "$log"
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
trace_status=0
python3 - "$RUNNER_TEMP/bazel-bep/cache-access.jsonl" "$hash" <<'PY' || trace_status=$?
from datetime import datetime
import json
from pathlib import Path
import sys

trace, digest = sys.argv[1:]
try:
    header, *events = map(json.loads, Path(trace).read_text().splitlines())
except (OSError, ValueError) as error:
    raise SystemExit(f"cannot read cache access trace: {error}")

expected_header = {
    "format": 1,
    "run": "github:12",
    "job": "1:ci",
    "scope": "shared",
    "queue_pending": 0,
    "truncated": False,
}
if header != expected_header or any(
    type(header[key]) is not type(value) for key, value in expected_header.items()
):
    raise SystemExit(f"unexpected cache access trace header: {header!r}")

upload_time = int(datetime.fromisoformat("2026-12-28T10:00:02+00:00").timestamp())
upload = [upload_time, "put", digest, None]
if not any(event == upload and type(event[0]) is int for event in events):
    raise SystemExit("cache access trace is missing the fixture's upload")
PY
check "capture records the run identity and completed upload" "$(is "$trace_status" 0)"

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
