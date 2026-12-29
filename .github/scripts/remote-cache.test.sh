#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cache="$script_dir/../actions/setup-bazel/remote-cache.sh"
work=$(realpath "$(mktemp -d)")

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export RUNNER_TEMP="$work/temp" HOME="$work/home"
export LEGION_CACHE_R2_ENDPOINT=endpoint.example LEGION_CACHE_R2_BUCKET=private-bucket
export LEGION_CACHE_R2_ACCESS_KEY_ID=example LEGION_CACHE_R2_SECRET_ACCESS_KEY=example
export BAZEL_REMOTE_WAIT_SECONDS=20
export GITHUB_RUN_ID=12 GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=ci
unset GITHUB_REF_NAME GITHUB_EVENT_NAME
mkdir -p "$RUNNER_TEMP" "$HOME"
trap 'RUNNER_TEMP="$work/temp" bash "$cache" stop; rm -rf "$work"' EXIT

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

folder_line() {
  local size
  size=$(du -sm -- "$proxy")
  printf "setup-bazel: bazel-remote's folder: %s MiB\n" "${size%%[[:space:]]*}"
}

drain() {
  status=0
  output=$(bash "$cache" "${1:-drain}" 2>&1) || status=$?
}

bash "$cache" start "$work/bazel-remote" 2.6.4
log="$RUNNER_TEMP/bazel-remote.log"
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
drain
wait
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

for part in daemon web; do
  GITHUB_JOB=main-cache bash "$cache" capture "main-cache:$part"
  cp "$RUNNER_TEMP/bazel-bep/cache-access.jsonl" "$work/$part.jsonl"
done
GITHUB_JOB=test-target bash "$cache" capture test-target
cp "$RUNNER_TEMP/bazel-bep/cache-access.jsonl" "$work/exact.jsonl"
bash "$cache" capture
cp "$RUNNER_TEMP/bazel-bep/cache-access.jsonl" "$work/ci.jsonl"

failed=$(printf 'b%.0s' {1..64})
printf '2026/12/28 10:00:04 GRPC BYTESTREAM WRITE COMPLETED: uploads/u/blobs/%s/8\n' "$failed" >> "$log"
printf '2026/12/28 10:00:04 S3 UPLOAD %s cas.v2/bb/%s Access Denied\n' "$LEGION_CACHE_R2_BUCKET" "$failed" >> "$log"
bash "$cache" capture
cp "$RUNNER_TEMP/bazel-bep/cache-access.jsonl" "$work/failed.jsonl"

ac_hash=$(printf 'c%.0s' {1..64})
ac_temp="$work/ac-proxy"
mkdir "$ac_temp"
ac_log="$ac_temp/bazel-remote.log"
printf '2026/12/28 10:00:01 S3 DOWNLOAD %s ac/cc/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$ac_hash" > "$ac_log"
printf '2026/12/28 10:00:02 GRPC AC PUT %s OK\n' "$ac_hash" >> "$ac_log"
RUNNER_TEMP="$ac_temp" bash "$cache" capture
cp "$ac_temp/bazel-bep/cache-access.jsonl" "$work/ac-download-only.jsonl"
printf '2026/12/28 10:00:03 S3 UPLOAD %s ac/cc/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$ac_hash" >> "$ac_log"
printf '2026/12/28 10:00:04 GRPC AC PUT %s OK\n' "$ac_hash" >> "$ac_log"
printf '2026/12/28 10:00:05 S3 DOWNLOAD %s ac/cc/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$ac_hash" >> "$ac_log"
RUNNER_TEMP="$ac_temp" bash "$cache" capture
cp "$ac_temp/bazel-bep/cache-access.jsonl" "$work/ac-held.jsonl"
cp "$ac_log" "$ac_temp/held.log"
printf '2026/12/28 10:00:06 S3 UPLOAD %s ac/cc/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$ac_hash" >> "$ac_log"
RUNNER_TEMP="$ac_temp" bash "$cache" capture
cp "$ac_temp/bazel-bep/cache-access.jsonl" "$work/ac-complete.jsonl"
cp "$ac_temp/held.log" "$ac_log"
printf '2026/12/28 10:00:03 S3 UPLOAD %s ac/cc/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$ac_hash" >> "$ac_log"
RUNNER_TEMP="$ac_temp" bash "$cache" capture
cp "$ac_temp/bazel-bep/cache-access.jsonl" "$work/ac-identical.jsonl"
printf '2026/12/28 10:00:01 GRPC AC PUT %s OK\n' "$ac_hash" > "$ac_log"
printf '2026/12/28 10:00:02 GRPC AC PUT %s Failed to write inline output: unexpected EOF\n' "$ac_hash" >> "$ac_log"
printf '2026/12/28 10:00:03 S3 UPLOAD %s ac/cc/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$ac_hash" >> "$ac_log"
RUNNER_TEMP="$ac_temp" bash "$cache" capture
cp "$ac_temp/bazel-bep/cache-access.jsonl" "$work/ac-rejected.jsonl"

scratch="$work/scratch-proxy"
mkdir "$scratch"
printf '%s\n' '2026/12/28 10:00:04 too many uploads queued' > "$scratch/bazel-remote.log"
printf '2026/12/28 10:00:05 S3 UPLOAD %s scratch/cas.v2/aa/%s OK\n' "$LEGION_CACHE_R2_BUCKET" "$hash" >> "$scratch/bazel-remote.log"
RUNNER_TEMP="$scratch" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF_NAME=scratch/control bash "$cache" capture test-target
cp "$scratch/bazel-bep/cache-access.jsonl" "$work/scratch.jsonl"

wrong_scope="$work/wrong-scope"
mkdir "$wrong_scope"
cp "$scratch/bazel-remote.log" "$wrong_scope/bazel-remote.log"
RUNNER_TEMP="$wrong_scope" drain capture
check "a backend prefix inconsistent with the job namespace fails capture" "$(is "$status" 1)"
check "the inconsistent log does not publish a trace" \
  "$([[ ! -e "$wrong_scope/bazel-bep/cache-access.jsonl" ]] && echo true || echo false)"
check "the namespace refusal omits the bucket name" "$(is "$output" 'could not sanitize the native cache access log')"

python3 - "$work" "$hash" "$LEGION_CACHE_R2_BUCKET" <<'PY'
import json
from pathlib import Path
import sys

work, digest, bucket = sys.argv[1:]
jobs = set()
for name in ("daemon", "web", "exact", "ci"):
    trace = Path(work, f"{name}.jsonl").read_text()
    assert bucket not in trace and "uploads/u" not in trace
    header, size, put = list(map(json.loads, trace.splitlines()))
    assert header["run"] == "github:12" and header["scope"] == "shared"
    assert header["upload_quiescence_confirmed"] is False
    jobs.add(header["job"])
    assert size[1:] == ["size", digest, 7]
    assert put[1:] == ["put", digest, None]
assert jobs == {"1:main-cache:daemon", "1:main-cache:web", "1:test-target", "1:ci"}

header, *events = map(json.loads, Path(work, "failed.jsonl").read_text().splitlines())
assert header["failed_uploads"] == 1 and header["queue_pending"] == 0
assert [op for _, op, _, _ in events].count("put") == 1

for case, pending, uploads, ambiguous in (
    ("download-only", 1, 0, False), ("held", 1, 1, False), ("complete", 0, 2, False),
    ("identical", 0, 2, True), ("rejected", 0, 1, True),
):
    header, *events = map(json.loads, Path(work, f"ac-{case}.jsonl").read_text().splitlines())
    assert header["queue_pending"] == pending, (case, header)
    assert header["failed_uploads"] == 0 and header["dropped_uploads"] == 0
    assert header["action_upload_accounting_ambiguous"] is ambiguous, (case, header)
    assert header["upload_quiescence_confirmed"] is False, (case, header)
    assert [op for _, op, _, _ in events].count("ac_put") == uploads

header, *events = map(json.loads, Path(work, "scratch.jsonl").read_text().splitlines())
assert header["scope"] == "scratch" and header["dropped_uploads"] == 1
assert [op for _, op, _, _ in events].count("put") == 1
assert events[-1][0] > put[0]
PY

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
