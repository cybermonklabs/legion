#!/usr/bin/env bash
# The cases of remote-cache.sh beside it: which job reads the remote cache, and how bazel-remote
# starts. A stand-in for bazel-remote records the flags it was started with, and listens on the
# gRPC address it was given, exits, or stays up without listening, as each case asks; each case
# runs on a free port of its own and in a directory of its own.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
remote_cache="$script_dir/remote-cache.sh"
work=$(mktemp -d)
cleanup() {
  local pid_file pid
  for pid_file in "$work"/*/temp/bazel-remote.pid; do
    [ -f "$pid_file" ] || continue
    read -r pid < "$pid_file"
    kill "$pid" 2>/dev/null || true
  done
  rm -rf "$work"
}
trap cleanup EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"

free_port() {
  python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'
}

# decide_case <dir> <builds> <head repository> <bucket>: runs decide in a directory of its own;
# out holds what it printed, status its exit, output its GITHUB_OUTPUT.
decide_case() {
  local d=$1
  mkdir -p "$d"
  : > "$d/output"
  out=$(env -u LEGION_CACHE_BUCKET GITHUB_OUTPUT="$d/output" BUILDS="$2" HEAD_REPOSITORY="$3" \
    REPOSITORY=example/legion LEGION_CACHE_BUCKET="$4" \
    bash "$remote_cache" decide 2>&1) && status=0 || status=$?
  output=$(cat "$d/output")
}

echo "case: decide: a job of this repository's pull request with the bucket value reads the cache"
decide_case "$work/decide-read" true example/legion bucket-value
check "exits 0" "$(is "$status" 0)"
check "writes read=true" "$(is "$output" read=true)"
check "prints no line that says the job has no remote cache" "$(is "$(contains "$out" 'no remote cache')" false)"
check "prints no bucket value" "$(is "$(contains "$out" 'bucket-value')" false)"

echo "case: decide: a merge group's job (no pull request) with the bucket value reads the cache"
decide_case "$work/decide-merge-group" true "" bucket-value
check "exits 0" "$(is "$status" 0)"
check "writes read=true" "$(is "$output" read=true)"

echo "case: decide: a fork's pull request reads no cache, and says so in one line"
decide_case "$work/decide-fork" true someone/legion ""
check "exits 0" "$(is "$status" 0)"
check "writes read=false" "$(is "$output" read=false)"
check "prints one line" "$(is "$(wc -l <<<"$out" | tr -d ' ')" 1)"
check "names the fork" "$(contains "$out" '^setup-bazel: no remote cache: .*fork someone/legion')"

echo "case: decide: a fork's pull request reads no cache even where the bucket value is set"
decide_case "$work/decide-fork-values" true someone/legion bucket-value
check "writes read=false" "$(is "$output" read=false)"
check "names the fork" "$(contains "$out" 'fork someone/legion')"
check "prints no bucket value" "$(is "$(contains "$out" 'bucket-value')" false)"

echo "case: decide: an empty bucket value reads no cache, and names the empty value"
decide_case "$work/decide-no-bucket" true example/legion ""
check "exits 0" "$(is "$status" 0)"
check "writes read=false" "$(is "$output" read=false)"
check "prints one line" "$(is "$(wc -l <<<"$out" | tr -d ' ')" 1)"
check "names LEGION_CACHE_BUCKET" "$(contains "$out" '^setup-bazel: no remote cache: LEGION_CACHE_BUCKET is empty')"

echo "case: decide: a job that runs no build or test reads no cache"
decide_case "$work/decide-no-build" false example/legion bucket-value
check "exits 0" "$(is "$status" 0)"
check "writes read=false" "$(is "$output" read=false)"
check "says the job runs no build or test" "$(contains "$out" '^setup-bazel: no remote cache: this job runs no Bazel build or test')"

echo "case: decide: a BUILDS that is neither true nor false is refused"
decide_case "$work/decide-builds-unknown" yes example/legion bucket-value
check "exits 2" "$(is "$status" 2)"
check "names BUILDS" "$(contains "$out" 'BUILDS')"

# stand_in <dir>: a bazel-remote at <dir>/bin/bazel-remote. It writes each argument on a line of
# <dir>/argv, then does what STAND_IN_MODE says: listen (on its --grpc_address), exit (3, with a
# line on stderr) or silent (stays up and listens nowhere).
stand_in() {
  mkdir -p "$1/bin"
  cat > "$1/bin/bazel-remote" <<'PY'
#!/usr/bin/env python3
import os
import socket
import sys
import time

record = os.environ["STAND_IN_RECORD"]
with open(os.path.join(record, "argv"), "w") as f:
    f.write("".join(arg + "\n" for arg in sys.argv[1:]))
mode = os.environ["STAND_IN_MODE"]
print("stand-in bazel-remote: mode " + mode, flush=True)
if mode == "exit":
    print("stand-in bazel-remote: cannot start", file=sys.stderr, flush=True)
    sys.exit(3)
if mode == "silent":
    while True:
        time.sleep(1)
address = next(arg.split("=", 1)[1] for arg in sys.argv[1:] if arg.startswith("--grpc_address="))
host, port = address.rsplit(":", 1)
server = socket.socket()
server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
server.bind((host, int(port)))
server.listen()
while True:
    connection, _ = server.accept()
    connection.close()
PY
  chmod +x "$1/bin/bazel-remote"
}

# start_case <dir> <mode> [wait seconds]: runs start in a directory of its own, with a ~/.bazelrc
# that holds one line already.
start_case() {
  local d=$1
  mkdir -p "$d/temp" "$d/home"
  stand_in "$d"
  printf 'common --repository_cache=/tmp/legion-bazel/repository-cache\n' > "$d/home/.bazelrc"
  grpc_port=$(free_port)
  http_port=$(free_port)
  out=$(STAND_IN_RECORD="$d" STAND_IN_MODE="$2" HOME="$d/home" RUNNER_TEMP="$d/temp" \
    LEGION_CACHE_BUCKET=bucket-value \
    BAZEL_REMOTE_GRPC_ADDRESS="127.0.0.1:$grpc_port" BAZEL_REMOTE_HTTP_ADDRESS="127.0.0.1:$http_port" \
    BAZEL_REMOTE_WAIT_SECONDS="${3:-30}" \
    bash "$remote_cache" start "$d/bin/bazel-remote" 2.6.4 2>&1) && status=0 || status=$?
}

echo "case: start: bazel-remote starts with the plan's flags, and ~/.bazelrc reads it"
d="$work/start"
start_case "$d" listen
check "exits 0" "$(is "$status" 0)"
want_argv="--dir=$d/temp/bazel-remote
--max_size=20
--storage_mode=uncompressed
--grpc_address=127.0.0.1:$grpc_port
--http_address=127.0.0.1:$http_port
--num_uploaders=0"
check "starts bazel-remote with exactly the plan's local flags, in order" "$(is "$(cat "$d/argv")" "$want_argv")"
want_rc="common --repository_cache=/tmp/legion-bazel/repository-cache
common --remote_cache=grpc://127.0.0.1:$grpc_port
common --remote_upload_local_results=false
common --remote_download_minimal
common --remote_download_regex=.*testlogs/.*
common --remote_timeout=10s
common --remote_retries=1
common --remote_retry_max_delay=1s
common --experimental_circuit_breaker_strategy=failure
common --experimental_remote_failure_rate_threshold=10
common --experimental_remote_failure_window_interval=60s"
check "adds the remote lines and R20's values to ~/.bazelrc after what it held" \
  "$(is "$(cat "$d/home/.bazelrc")" "$want_rc")"
check "prints the proof line" \
  "$(contains "$out" "^setup-bazel: remote cache bazel-remote 2.6.4 at grpc://127.0.0.1:$grpc_port")"
check "names bazel-remote's log" "$(contains "$out" "$d/temp/bazel-remote.log")"
check "prints no bucket value" "$(is "$(contains "$out" 'bucket-value')" false)"
check "leaves bazel-remote running after the step" \
  "$(read -r pid < "$d/temp/bazel-remote.pid" && kill -0 "$pid" 2>/dev/null && echo true || echo false)"
check "bazel-remote's own output goes to its log" \
  "$(contains "$(cat "$d/temp/bazel-remote.log")" 'stand-in bazel-remote: mode listen')"

echo "case: start: bazel-remote that exits before its port answers fails the step, naming why"
d="$work/start-exits"
start_case "$d" exit
check "exits 1" "$(is "$status" 1)"
check "names the exit and its status" \
  "$(contains "$out" "::error::setup-bazel: bazel-remote exited with status 3 before its gRPC port 127.0.0.1:$grpc_port answered")"
check "prints bazel-remote's log" "$(contains "$out" 'stand-in bazel-remote: cannot start')"
check "adds no remote line to ~/.bazelrc" "$(is "$(contains "$(cat "$d/home/.bazelrc")" 'remote')" false)"

echo "case: start: a port that never answers fails the step at the wait's end, naming it"
d="$work/start-silent"
start_case "$d" silent 1
check "exits 1" "$(is "$status" 1)"
check "names the address and the wait" \
  "$(contains "$out" "::error::setup-bazel: bazel-remote's gRPC port 127.0.0.1:$grpc_port did not answer within 1 s")"
check "stops the bazel-remote it started" \
  "$(read -r pid < "$d/temp/bazel-remote.pid" && sleep 0.5 && kill -0 "$pid" 2>/dev/null && echo false || echo true)"
check "adds no remote line to ~/.bazelrc" "$(is "$(contains "$(cat "$d/home/.bazelrc")" 'remote')" false)"

echo "case: start: a gRPC port that already answers is refused before bazel-remote starts"
d="$work/start-taken"
mkdir -p "$d"
taken=$(free_port)
python3 -c 'import socket, sys, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(); time.sleep(30)' "$taken" &
holder=$!
until (exec 3<>"/dev/tcp/127.0.0.1/$taken") 2>/dev/null; do sleep 0.1; done
mkdir -p "$d/temp" "$d/home"
stand_in "$d"
: > "$d/home/.bazelrc"
out=$(STAND_IN_RECORD="$d" STAND_IN_MODE=listen HOME="$d/home" RUNNER_TEMP="$d/temp" \
  LEGION_CACHE_BUCKET=bucket-value \
  BAZEL_REMOTE_GRPC_ADDRESS="127.0.0.1:$taken" BAZEL_REMOTE_HTTP_ADDRESS="127.0.0.1:$(free_port)" \
  BAZEL_REMOTE_WAIT_SECONDS=30 bash "$remote_cache" start "$d/bin/bazel-remote" 2.6.4 2>&1) &&
  status=0 || status=$?
kill "$holder" 2>/dev/null || true
check "exits 1" "$(is "$status" 1)"
check "names the address something already answers on" \
  "$(contains "$out" "::error::setup-bazel: something already answers on 127.0.0.1:$taken")"
check "starts no bazel-remote" "$(is "$([ -e "$d/argv" ] && echo started || echo none)" none)"

echo "case: start: an empty bucket value is refused"
d="$work/start-no-bucket"
mkdir -p "$d/temp" "$d/home"
stand_in "$d"
out=$(STAND_IN_RECORD="$d" STAND_IN_MODE=listen HOME="$d/home" RUNNER_TEMP="$d/temp" \
  LEGION_CACHE_BUCKET="" \
  BAZEL_REMOTE_GRPC_ADDRESS="127.0.0.1:$(free_port)" BAZEL_REMOTE_HTTP_ADDRESS="127.0.0.1:$(free_port)" \
  BAZEL_REMOTE_WAIT_SECONDS=30 bash "$remote_cache" start "$d/bin/bazel-remote" 2.6.4 2>&1) &&
  status=0 || status=$?
check "exits 2" "$(is "$status" 2)"
check "names LEGION_CACHE_BUCKET" "$(contains "$out" 'LEGION_CACHE_BUCKET')"

echo "case: no verb is refused"
out=$(bash "$remote_cache" 2>&1) && status=0 || status=$?
check "exits 2" "$(is "$status" 2)"
check "prints the usage" "$(contains "$out" 'usage: remote-cache.sh')"

summary "remote-cache.sh decides which job reads the remote cache and starts bazel-remote"
