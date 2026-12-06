#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
rig="$script_dir/ci-tools-proof.sh"
work=$(mktemp -d)
# The local server the stand-in case below starts, stopped with the run however it ends.
server=""
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$work"' EXIT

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
# That listing predates the status field, so each record carries the status its shape is
# answered with: the fault proxy's 504 for the faulted host, ghcr.io's 200 for the token and its
# 307 for the blob, the store's 200, none at all (000) from the dead address, and npm's 200.
legitimate_log() {
  repeat 18 "seconds=0 decision=shortened host=github.com exit=22 http=504 full-ladder=none"
  printf '%s\n' \
    "seconds=63 decision=full host=github.com exit=22 http=504 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 http=200 full-ladder=crane-head" \
    "seconds=0 decision=full host=ghcr.io exit=0 http=307 full-ladder=crane-head" \
    "seconds=1 decision=full host=pkg-containers.githubusercontent.com exit=0 http=200 full-ladder=crane-head"
  repeat 11 "seconds=0 decision=shortened host=127.0.0.1 exit=7 http=000 full-ladder=none"
  repeat 33 "seconds=1 decision=full host=registry.npmjs.org exit=0 http=200 full-ladder=none"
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
fifth="seconds=0 decision=full host=ghcr.io exit=0 http=200 full-ladder=crane-head"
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
run_report "$(repeat 65 "seconds=63 decision=full host=github.com exit=22 http=504 full-ladder=crane-head")"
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
run_report "$(repeat 65 "seconds=10 decision=full host=github.com exit=22 http=504 full-ladder=crane-head")"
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

echo "case: a shortened fetch that curl ended with exit 0 on a refusal's status is a refusal"
# ci_tools_curl runs curl without --fail, so that a 404 is one request, and returns 22 itself for
# such an answer: the curl the stand-in runs exits 0 on it. The dead address reached through the
# fault proxy is answered the proxy's 502 so, which job 145714816069 (head f71ee8fe) read as four
# shortened fetches of 127.0.0.1 that exited 0.
for code in 404 502; do
  run_report "$log"$'\n'"seconds=1 decision=shortened host=127.0.0.1 exit=0 http=$code full-ladder=none"
  check "a $code with curl exit 0 passes" "$(is "$status" 0)"
  check "  and prints the closing sentence" "$(contains "$out" "$closing")"
  check "  and prints the status beside the exit" "$(contains "$out" "127.0.0.1: shortened, curl exit 0, HTTP $code, 1s")"
done

echo "case: a shortened fetch that served the bytes still refuses the job"
# A 307 is the source answering, as ci_tools__curl_held reads it: the blob request fetches the
# address it names.
for code in 200 307; do
  run_report "$log"$'\n'"seconds=1 decision=shortened host=127.0.0.1 exit=0 http=$code full-ladder=none"
  check "a $code with curl exit 0 exits 1" "$(is "$status" 1)"
  check "  naming the host as served" \
    "$(contains "$out" "the fetch of 127.0.0.1 was shortened and then served the bytes, curl exiting 0 on an answer below 400")"
  check "  and no other refusal speaks" "$(is "$(error_count "$out")" 1)"
done

echo "case: a fetch left on the ladder that spent one is read by its status as well as its exit"
run_report "$log"$'\n'"seconds=63 decision=full host=registry.npmjs.org exit=0 http=503 full-ladder=none"
check "a 503 after the ladder with curl exit 0 exits 1" "$(is "$status" 1)"
check "  read as a refusal the stand-in did not recognise" \
  "$(contains "$out" "the fetch of registry.npmjs.org stayed on the pinned ladder, took at least 45 s and failed")"
check "  and not as a ladder that rode out a flap" "$(is "$(contains "$out" '::warning::')" false)"
check "  and no other refusal speaks" "$(is "$(error_count "$out")" 1)"
run_report "$log"$'\n'"seconds=63 decision=full host=registry.npmjs.org exit=0 http=200 full-ladder=none"
check "a 200 after the ladder passes" "$(is "$status" 0)"
check "  with the warning that it rode out a flap" \
  "$(contains "$out" "the fetch of registry.npmjs.org stayed on the pinned ladder, took at least 45 s and served the bytes")"

echo "case: a line without the status field is refused as a line of another shape"
run_report "$log"$'\n'"seconds=1 decision=shortened host=127.0.0.1 exit=0 full-ladder=none"
check "exits 1" "$(is "$status" 1)"
check "names the six fields" \
  "$(contains "$out" "is not the six-field line write_stand_in's printf writes (seconds= decision= host= exit= http= full-ladder=")"

echo "case: the stand-in reads the status each caller's fetch ended on, and changes nothing it prints"
# The stand-in the shorten-ladder verb writes, over a local server, under each caller this job
# runs curl through: ci_tools_curl, ci_tools__curl_held and ci_tools_registry_head of
# ci-tools.sh, and the probe verb's request with its `-w` of two fields. Every call but the
# last is made through the stand-in and through the real curl, and must print the same stdout
# and stderr and end with the same status either way. Each call is shortened: http_proxy names
# the dead address, which is the stand-in's dead-proxy rule, while no_proxy sends the request
# past it to the server. GITHUB_PATH is emptied so that the verb writes no line to this job's.
stand_dir=$(mktemp -d "$work/stand-in.XXXXXX")
RUNNER_TEMP="$stand_dir" GITHUB_PATH='' "$rig" shorten-ladder > /dev/null
stand_bin="$stand_dir/ci-tools-proof/bin"
stand_log="$stand_dir/ci-tools-proof/curl.log"
python3 - "$stand_dir/port" <<'PY' &
import http.server
import os
import sys

port_file = sys.argv[1]


class Handler(http.server.BaseHTTPRequestHandler):
    def answer(self, body):
        status = {"/served": 200, "/refused": 404, "/moved": 307}.get(self.path, 404)
        payload = b"served\n" if status == 200 else b""
        self.send_response(status)
        if status == 307:
            self.send_header("Location", "/served")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        if body:
            self.wfile.write(payload)

    def do_GET(self):
        self.answer(True)

    def do_HEAD(self):
        self.answer(False)

    def log_message(self, *args):
        pass


server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file + ".part", "w") as handle:
    handle.write(str(server.server_address[1]))
os.rename(port_file + ".part", port_file)
server.serve_forever()
PY
server=$!
waited=0
while [ ! -s "$stand_dir/port" ] && [ "$waited" -lt 100 ]; do
  sleep 0.1
  waited=$((waited + 1))
done
[ -s "$stand_dir/port" ] || { echo "  FAIL: the stand-in case's server wrote no port" >&2; exit 1; }
base="http://127.0.0.1:$(cat "$stand_dir/port")"

# call <PATH> <command> <argument…>: the command, a function of ci-tools.sh or curl itself, run
# with that PATH and the proxy variables above; sets out, err and status.
call() {
  local path=$1
  shift
  set +e
  out=$(PATH="$path" http_proxy="http://127.0.0.1:1" https_proxy='' HTTP_PROXY='' HTTPS_PROXY='' \
    no_proxy=127.0.0.1 NO_PROXY=127.0.0.1 \
    bash -euo pipefail -c 'source "$1"; "$2" "${@:3}"' bash "$script_dir/ci-tools.sh" "$@" \
    2> "$stand_dir/err" < /dev/null)
  status=$?
  set -e
  err=$(cat "$stand_dir/err")
}

# through_both <label> <the status line's tail> <command> <argument…>: the command through the
# real curl and then through the stand-in, which must print and end the same, and the line the
# stand-in wrote for it, which must end with <the status line's tail>.
through_both() {
  local label=$1 tail=$2 real
  shift 2
  call "$PATH" "$@"
  real="$status|$out|$err"
  call "$stand_bin:$PATH" "$@"
  check "$label: the same status, stdout and stderr as the real curl's" "$(is "$status|$out|$err" "$real")"
  check "  and the stand-in's line ends $tail" \
    "$(contains "$(tail -n 1 "$stand_log")" "decision=shortened host=127.0.0.1 $tail full-ladder=none\$")"
}

through_both "ci_tools_curl of a 404" "exit=0 http=404" ci_tools_curl "$stand_dir/fetched" 5 "$base/refused"
check "  which ci_tools_curl returns as 22" "$(is "$status" 22)"
through_both "ci_tools_curl of a 307 it follows" "exit=0 http=200" ci_tools_curl "$stand_dir/fetched" 5 "$base/moved"
check "  which ends on the bytes" "$(is "$(cat "$stand_dir/fetched")" served)"
through_both "ci_tools__curl_held of a 307 it follows none of" "exit=0 http=307" \
  ci_tools__curl_held "$stand_dir/fetched" 5 "$base/moved"
check "  which prints the status and the address" "$(is "$out" "307 $base/served")"
through_both "ci_tools_registry_head, which names its own header file" "exit=0 http=404" \
  ci_tools_registry_head token "$stand_dir/headers" "$base/refused"
check "  which still holds the answer's status line" "$(contains "$(cat "$stand_dir/headers")" '^HTTP/1\.0 404')"
through_both "the probe verb's request" "exit=0 http=404" \
  curl -sS --max-time 15 -o /dev/null -w '%{http_code} %{http_connect}' "$base/refused"
check "  which prints both fields" "$(is "$out" "404 000")"
call "$stand_bin:$PATH" ci_tools_curl "$stand_dir/fetched" 5 "http://127.0.0.1:1/nothing"
check "a fetch nothing answered reads 000" \
  "$(contains "$(tail -n 1 "$stand_log")" "decision=shortened host=127.0.0.1 exit=7 http=000 full-ladder=none\$")"
check "the stand-in leaves no header file of its own behind" \
  "$(is "$(find "$stand_dir/ci-tools-proof" -name 'headers.*' | wc -l)" 0)"
kill "$server" 2>/dev/null || true
server=""


# run_case <seconds the install took> <the install step's timeout-minutes>: `report` over a case
# whose own `corrupt` wrote its mark that many seconds ago, as the install step before it
# refused, with nothing served and nothing faulted.
run_case() {
  local case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case_dir/ci-tools-proof"
  printf 'started=%s\norigin=0\nfault=0\n' "$(($(date +%s) - $1))" > "$case_dir/ci-tools-proof/mark"
  set +e
  out=$(RUNNER_TEMP="$case_dir" "$rig" report crane-second-source --outcome failure --row crane \
    --limit-minutes "$2" 2>&1)
  status=$?
  set -e
}

echo "case: each case's bound is its install's own limit less 60 s"
check "a 4-minute install is read against 180 s" "$(is "$("$rig" install-bound 4)" 180)"
check "a 10-minute install against 540 s" "$(is "$("$rig" install-bound 10)" 540)"
set +e
out=$("$rig" install-bound 1 2>&1)
status=$?
set -e
check "a 1-minute limit, which leaves no second, is refused" \
  "$(is "$status:$(contains "$out" "a limit of 1 minutes leaves no second under the 60s")" 1:true)"
set +e
out=$("$rig" install-bound '4m' 2>&1)
status=$?
set -e
check "a limit that is no whole number of minutes is refused" \
  "$(is "$status:$(contains "$out" "'4m' is no whole number of minutes")" 1:true)"

echo "case: a refusal just under its case's bound reads as a refusal"
# The setup-bun cases' 4-minute limit leaves 180 s; 5 s under it, so the second the report takes
# to run cannot carry the reading past it.
run_case 175 4
check "exits 0" "$(is "$status" 0)"
check "it reads the install against the bound its own limit leaves" \
  "$(contains "$out" "the install of this case took 17[5-9]s, against the 180s its step's limit of 4 minutes leaves it")"
check "and the case reads as it must" "$(contains "$out" "the case reads as it must")"

echo "case: an install the runner cut at its limit reads as a hang"
run_case 240 4
check "exits 1" "$(is "$status" 1)"
check "names the bound it reached and the limit it comes from" \
  "$(contains "$out" "the install took 24[0-9]s, which reaches the 180s its step's limit of 4 minutes leaves it, so the runner ended that step at its own timeout-minutes")"
check "the same 240 s under a 10-minute limit reads as a refusal" "$(run_case 240 10; is "$status" 0)"

echo "case: report refuses a case read against no limit"
case_dir=$(mktemp -d "$work/case.XXXXXX")
mkdir -p "$case_dir/ci-tools-proof"
printf 'started=%s\n' "$(date +%s)" > "$case_dir/ci-tools-proof/mark"
set +e
out=$(RUNNER_TEMP="$case_dir" "$rig" report crane-second-source --outcome failure --row crane 2>&1)
status=$?
set -e
check "exits 1 naming --limit-minutes" \
  "$(is "$status:$(contains "$out" "report: --limit-minutes, the install step's own timeout-minutes, is required")" 1:true)"

echo "case: the control reads each install with nowhere to go against its own limit's bound"
# nowhere <bun's window in seconds> <bun's limit>: the control over nine failed installs whose
# marks are 10 s apart but bun's, which is the given window; the check itself runs 5 s after
# the last mark. Run from the repository root, as the job's step runs it.
nowhere() {
  local now t names=(CRANE CHANGIE GOTESTSUM JJ BUN ELAN UV PULUMI_DOCKER PULUMI_CLI) name
  local -a env=()
  now=$(date +%s)
  t=$((now - 5 - 7 * 10 - $1))
  for name in "${names[@]}"; do
    env+=("$name=failure" "${name}_AT=$t" "${name}_LIMIT_MINUTES=7")
    if [ "$name" = BUN ]; then t=$((t + $1)); else t=$((t + 10)); fi
  done
  env+=("BUN_LIMIT_MINUTES=$2")
  set +e
  out=$(cd "$script_dir/../.." && env "${env[@]}" .github/scripts/tool-fallback-nowhere-controls.sh 2>&1)
  status=$?
  set -e
}
nowhere 175 4
check "bun's 175 s under its 4-minute limit's 180 s: exits 0" "$(is "$status" 0)"
check "it names each install's bound" \
  "$(contains "$out" "no install with nowhere to go for bun may reach the 180s its step's limit of 4 minutes leaves it")"
nowhere 240 4
check "bun cut at its 4-minute limit: exits 1, naming bun" \
  "$(is "$status:$(contains "$out" "the install with nowhere to go for bun reached the bound its own step's limit leaves it")" 1:true)"
nowhere 240 7
check "the same 240 s under a 7-minute limit: exits 0" "$(is "$status" 0)"
nowhere 10 ''
check "an install with no limit in the env: exits 1, naming it" \
  "$(is "$status:$(contains "$out" "the install with nowhere to go for bun has the limit '' in this step's env")" 1:true)"

summary "ci-tools-proof.sh's stand-in curl, ladder-report, report and install-bound, and the nowhere control"
