#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
rig="$script_dir/ci-tools-proof.sh"
work=$(mktemp -d)
pids=()
cleanup() {
  local pid
  for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
  rm -rf "$work"
}
trap cleanup EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

repeat() {
  local i
  for ((i = 0; i < $1; i++)); do printf '%s\n' "$2"; done
}

# legitimate_log: 66 records of a run that must pass. Merge_group run 42975857631, job
# 130374882879 (`tool-fallback`, success, head 9300f28b1c) read 65 records on a runner, and the
# three that carry the name are the one case that keeps the pinned ladder, at 63 s, 0 s and 1 s
# (records 18 to 20 of its listing). That case now makes a fourth fetch: the blob request to
# ghcr.io follows no redirect, since it carries the pull token, so the store ghcr.io's 307 points
# at, pkg-containers.githubusercontent.com, is read in a call of its own (ci-tools-proof.sh's
# LADDER_RECORDS says where). This log keeps the first two as they are, writes the third, the
# blob that read 1 s, as the blob request at 0 s and the store's read at 1 s, and puts the other
# 62 in three shapes that no refusal of the verb reads: 18 refusals of the faulted release host,
# 11 refusals of the dead address and 33 fetches that served the bytes. That listing mixes its
# hosts in another order; the verb reads no order. Every case below is built from this one log.
legitimate_log() {
  repeat 18 "seconds=0 decision=shortened host=github.com exit=22 full-ladder=none"
  printf '%s\n' \
    "seconds=63 decision=full host=github.com exit=22 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 full-ladder=crane-head" \
    "seconds=1 decision=full host=pkg-containers.githubusercontent.com exit=0 full-ladder=crane-head"
  repeat 11 "seconds=0 decision=shortened host=127.0.0.1 exit=7 full-ladder=none"
  repeat 33 "seconds=1 decision=full host=registry.npmjs.org exit=0 full-ladder=none"
}

run_report() {
  local case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/ci-tools-proof"
  printf '%s\n' "$1" > "$case_dir/ci-tools-proof/curl.log"
  set +e
  out=$(RUNNER_TEMP="$case_dir" "$rig" ladder-report 2>&1)
  status=$?
  set -e
}

error_count() { grep -c -- '::error::' <<<"$1" || true; }

closing="every fetch this job shortened is one it arranged to fail, and the one case that kept the pinned ladder measured it inside the window"

log=$(legitimate_log)

echo "case: a legitimate log passes"
run_report "$log"
check "exits 0" "$(is "$status" 0)"
check "prints the count it read beside the bound" \
  "$(contains "$out" "4 of those fetches carried CI_TOOLS_PROOF_FULL_LADDER, and this rig holds that count to 4")"
check "prints the closing sentence" "$(contains "$out" "$closing")"

echo "case: one record more than the bound is refused"
fifth="seconds=0 decision=full host=ghcr.io exit=0 full-ladder=crane-head"
run_report "$log"$'\n'"$fifth"
check "exits 1" "$(is "$status" 1)"
check "names the count it read and the bound" \
  "$(contains "$out" "5 fetches of this job carried CI_TOOLS_PROOF_FULL_LADDER, over the 4 this rig holds that count to, and the names they carried it under are: crane-head")"
check "prints no closing sentence" "$(is "$(contains "$out" "$closing")" false)"
check "no other refusal speaks" "$(is "$(error_count "$out")" 1)"

echo "case: a log whose every record carries the name is refused"
# The log dispatch://INFRA-2850 was filed against. Before the count refusal the verb read one
# name and a measurement inside the window here, passed, and printed a closing sentence that is
# false of this log: every one of these 65 fetches kept the pinned ladder and none was shortened.
run_report "$(repeat 65 "seconds=63 decision=full host=github.com exit=22 full-ladder=crane-head")"
check "exits 1" "$(is "$status" 1)"
check "names the count it read and the bound" \
  "$(contains "$out" "65 fetches of this job carried CI_TOOLS_PROOF_FULL_LADDER, over the 4 this rig holds that count to, and the names they carried it under are: crane-head")"
# The verb's header and the ladder-report step's comment say the count prints on every run that
# reads the log through, whether that reading passes or refuses. The legitimate case holds the
# passing half; this assertion holds the refusing half, and it is what reddens when that line
# moves onto the pass path.
check "prints the count it read beside the bound, on a run that refuses" \
  "$(contains "$out" "65 of those fetches carried CI_TOOLS_PROOF_FULL_LADDER, and this rig holds that count to 4")"
check "prints no closing sentence" "$(is "$(contains "$out" "$closing")" false)"
check "no other refusal speaks" "$(is "$(error_count "$out")" 1)"

echo "case: a log under the floor is refused for its records as well"
# The comment above the count refusal in ci-tools-proof.sh's ladder_report says that refusal
# stands on its own and is no further arm of the window chain above it. This log is the case
# above with one field changed, 10 s in place of 63 s, so it takes that chain's under-floor arm,
# and written as a further `elif` the verb would then say nothing of its 65 records at all.
# That rewrite is what the two assertions below on the count refusal and on the number of
# refusals redden for.
run_report "$(repeat 65 "seconds=10 decision=full host=github.com exit=22 full-ladder=crane-head")"
check "exits 1" "$(is "$status" 1)"
check "the under-floor refusal speaks" \
  "$(contains "$out" "measured 10 s, under the floor of 45 s, so it stopped driving the real ladder")"
check "the count refusal speaks beside it" \
  "$(contains "$out" "65 fetches of this job carried CI_TOOLS_PROOF_FULL_LADDER, over the 4 this rig holds that count to")"
check "no refusal speaks beside those two" "$(is "$(error_count "$out")" 2)"

echo "case: a log with no record of that name still refuses for the old reason"
# The legitimate log with one field changed on every record and nothing else. A run where the
# variable reaches no step writes a log of another shape as well, since the stand-in then
# shortens every fetch of a faulted host; this fixture holds the records where they were, so
# that the count is the one thing between it and the case above.
run_report "${log//full-ladder=crane-head/full-ladder=none}"
check "exits 1" "$(is "$status" 1)"
check "the refusal that was there before speaks" \
  "$(contains "$out" "no fetch of this job carried CI_TOOLS_PROOF_FULL_LADDER")"
check "the count refusal stays silent" "$(is "$(contains "$out" "fetches of this job carried")" false)"
# The 63 s record of the kept case now carries no name either, so the verb reads it as a fetch
# that stayed on the pinned ladder and failed. That second refusal is what this fixture must
# produce, and not a defect of it: the one record above the floor is the measurement of the
# ladder, and nothing but the name tells the verb that this job arranged that refusal.
check "the unrecognised-refusal reading names the host" \
  "$(contains "$out" "the fetch of github.com stayed on the pinned ladder")"
check "the unrecognised-refusal reading says what it read" \
  "$(contains "$out" "so this job arranged a refusal whose shape the stand-in curl does not recognise")"
check "no refusal speaks beside those two" "$(is "$(error_count "$out")" 2)"

# All traffic below stays on loopback. The forwarder's stand-in upstream is a dead port.
wait_for() {
  local waited=0
  while [ ! -s "$1" ]; do
    sleep 0.1
    waited=$((waited + 1))
    [ "$waited" -lt 300 ] || { echo "  FAIL: $1 was never written" >&2; exit 1; }
  done
}
listen() {
  python3 - "$1" "$work" <<'PY' &
import http.server
import os
import sys
name, work = sys.argv[1], sys.argv[2]
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with open(os.path.join(work, f"{name}.log"), "a", encoding="utf-8") as log:
            log.write(f"{self.path}\n")
        self.send_response(200)
        self.send_header("Content-Length", "0")
        self.end_headers()
    def log_message(self, *args):
        pass
server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
port_file = os.path.join(work, f"{name}.port")
with open(f"{port_file}.tmp", "w", encoding="utf-8") as handle:
    handle.write(f"{server.server_address[1]}\n")
os.replace(f"{port_file}.tmp", port_file)
server.serve_forever()
PY
  pids+=("$!")
  wait_for "$work/$1.port"
}
through() {
  curl -sS --noproxy '' --proxy "$1" --max-time 15 -o /dev/null -w '%{http_code}' "$2" 2>/dev/null || true
}
listen faulted-origin
listen passed-origin
faulted_port=$(<"$work/faulted-origin.port")
passed_port=$(<"$work/passed-origin.port")

echo "case: the fault proxy's host:port entry faults that address alone"
python3 "$script_dir/ci-fault-proxy.py" --mode fail --hosts "example.invalid,127.0.0.1:$faulted_port" \
  --port 0 --port-file "$work/proxy.port" 2> "$work/proxy.log" &
pids+=("$!")
wait_for "$work/proxy.port"
proxy="http://127.0.0.1:$(<"$work/proxy.port")"
check "the named address answers 504" "$(is "$(through "$proxy" "http://127.0.0.1:$faulted_port/repos/example/jj/releases/tags/v1")" 504)"
check "its listener receives nothing" "$(is "$([ -e "$work/faulted-origin.log" ] && echo read || echo none)" none)"
check "another port of the host is passed on" "$(is "$(through "$proxy" "http://127.0.0.1:$passed_port/asset")" 200)"
check "the passed listener receives the request" "$(is "$(<"$work/passed-origin.log")" /asset)"
check "a bare name still holds its subdomains" "$(is "$(through "$proxy" "http://api.example.invalid/")" 504)"

echo "case: under the fault the forwarder's address answers 504 and the forwarder records nothing"
step_temp="$work/step-runner-temp"
rig_temp="$work/rig-runner-temp"
mkdir -p "$step_temp" "$rig_temp"
recorder_env=(env -u API_RECORD_TEST_FORWARD -u API_RECORD_FORWARD_LISTEN RUNNER_TEMP="$step_temp" API_RECORD_TEST=1 API_RECORD_TEST_CHANNEL_PID=''
  API_RECORD_TEST_UPSTREAM=127.0.0.1:1 INPUT_MATRIX='{}' GITHUB_REPOSITORY=example/project GITHUB_REPOSITORY_ID=42
  GITHUB_RUN_ID=123 GITHUB_RUN_ATTEMPT=1 GITHUB_WORKFLOW_REF=example/project/.github/workflows/test.yaml@main
  GITHUB_EVENT_NAME=pull_request GITHUB_JOB=test API_RECORD_JOB_WORKFLOW=.github/workflows/test.yaml)
"${recorder_env[@]}" node "$script_dir/../actions/api-record/main.cjs" > "$work/open.log" 2>&1
# shellcheck disable=SC2016 # the child expands its own environment
test_script='RUNNER_TEMP="$1" API_RECORD_FORWARD_LISTEN="${API_RECORD_TEST_FORWARD#http://}" "$2" start-fault > "$3/start-fault.log" 2>&1
proxy=$(sed -n "s/^proxy=//p" "$1/ci-tools-proof/fault.state")
printf "%s\n" "$API_RECORD_TEST_FORWARD" > "$3/forwarder"
curl -sS --noproxy "" --proxy "$proxy" --max-time 15 -o /dev/null -w "%{http_code}" \
  "$API_RECORD_TEST_FORWARD/repos/example/jj/releases/tags/v1" > "$3/forwarder.status" 2>/dev/null || true
curl -sS --noproxy "" --proxy "$proxy" --max-time 15 -o /dev/null -w "%{http_code}" \
  "http://127.0.0.1:$4/asset" > "$3/origin.status" 2>/dev/null || true'
set +e
"${recorder_env[@]}" node "$step_temp/api-record/cli.cjs" forward --listen 127.0.0.1:0 --env API_RECORD_TEST_FORWARD -- \
  bash -c "$test_script" test "$rig_temp" "$rig" "$work" "$passed_port" > "$work/forward.log" 2>&1
status=$?
set -e
# main's rig does not own the proxy lifetime: find its pid from the proxy's own startup line.
if [ -s "$rig_temp/ci-tools-proof/fault.log" ]; then
  pid=$(sed -n 's/^ci-fault-proxy: mode=.* pid=\([0-9]*\)$/\1/p' "$rig_temp/ci-tools-proof/fault.log")
  [ -z "$pid" ] || pids+=("$pid")
fi
check "the forwarder and child exit 0" "$(is "$status" 0)"
forwarder=$(cat "$work/forwarder" 2>/dev/null || true)
check "the child gets the active forwarder address" "$(contains "$forwarder" '^http://127\.0\.0\.1:[1-9][0-9]*$')"
check "the proxy faults the exact forwarder address" \
  "$(contains "$(cat "$work/start-fault.log" 2>/dev/null)" "get.helm.sh,${forwarder#http://} and passing")"
check "the forwarder address answers 504" "$(is "$(cat "$work/forwarder.status" 2>/dev/null)" 504)"
check "the origin on another port still answers 200" "$(is "$(cat "$work/origin.status" 2>/dev/null)" 200)"
check "the forwarder recorded no request" \
  "$(is "$(grep -c '"kind":"request_start"' "$step_temp/api-record/journal.jsonl" || true)" 0)"

echo "case: start-fault refuses a malformed fixed-listen address"
set +e
out=$(RUNNER_TEMP="$work/malformed" API_RECORD_FORWARD_LISTEN=example.invalid:14237 "$rig" start-fault 2>&1)
status=$?
set -e
if [ -s "$work/malformed/ci-tools-proof/fault.log" ]; then
  pid=$(sed -n 's/^ci-fault-proxy: mode=.* pid=\([0-9]*\)$/\1/p' "$work/malformed/ci-tools-proof/fault.log")
  [ -z "$pid" ] || pids+=("$pid")
fi
check "exits 1" "$(is "$status" 1)"
check "names the malformed setting" "$(contains "$out" 'API_RECORD_FORWARD_LISTEN.*no 127.0.0.1:<port>')"

summary "ci-tools-proof.sh ladder-report"
