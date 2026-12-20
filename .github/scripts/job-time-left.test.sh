#!/usr/bin/env bash
# Tests for .github/scripts/job-time-left.sh, over a stand-in curl that logs its arguments and its
# standard input and answers a jobs list: the seconds left before the job's limit less the reserve,
# from the started_at of the job whose check run is CHECK_RUN_ID; JOB_TIMEOUT_MINUTES where
# JOB_MINUTES is unset; the token on curl's standard input and never on its command line; and, each
# naming its cause, a refused request, a list that names no such job or two of them, a job with no
# start, and a malformed limit, reserve or check run.
#
# Run from anywhere: .github/scripts/job-time-left.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin"

# The stand-in curl: logs its arguments to $work/curl.args and its standard input to
# $work/curl.stdin, then exits $STUB_CURL_EXIT where set, else prints $STUB_JOBS.
cat > "$work/bin/curl" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" > "$STUB_WORK/curl.args"
cat > "$STUB_WORK/curl.stdin"
if [ -n "${STUB_CURL_EXIT:-}" ]; then
  echo "curl: (22) The requested URL returned error: 403" >&2
  exit "$STUB_CURL_EXIT"
fi
printf '%s\n' "$STUB_JOBS"
STUB
chmod +x "$work/bin/curl"

# jobs <started_at of check run 77>: a jobs list of the attempt with ci-ok (check run 78) and the
# leg whose check run is 77.
jobs() {
  jq -cn --arg started "$1" '{total_count: 2, jobs: [
    {name: "ci-ok", check_run_url: "https://api.github.com/repos/o/r/check-runs/78", started_at: "2026-01-01T00:00:00Z"},
    {name: "test-arm64 (1)", check_run_url: "https://api.github.com/repos/o/r/check-runs/77", started_at: $started}]}'
}

# left [<VAR=value>...]: runs the script as check run 77 of attempt 2 of run 4711 with a limit of
# 10 minutes, the token t0ken and $STUB_JOBS, with the assignments given; stdout in $out, stderr in
# $err, exit status in $status.
left() {
  status=0
  out=$(env -u JOB_TIMEOUT_MINUTES -u RESERVE_SECONDS PATH="$work/bin:$PATH" STUB_WORK="$work" GITHUB_TOKEN=t0ken \
    GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=4711 GITHUB_RUN_ATTEMPT=2 GITHUB_API_URL=https://api.example CHECK_RUN_ID=77 \
    JOB_MINUTES=10 "$@" bash "$script_dir/job-time-left.sh" 2> "$work/err") || status=$?
  err=$(< "$work/err")
}

# near <a> <b>: true when the two whole numbers differ by at most 2 (the clock moves while it runs).
near() { [ "$1" -ge $(($2 - 2)) ] && [ "$1" -le $(($2 + 2)) ] && echo true || echo false; }

echo "case: the time left is the job's limit less its age and the reserve"
STUB_JOBS=$(jobs "$(date -u -d '-100 seconds' +%Y-%m-%dT%H:%M:%SZ)")
export STUB_JOBS
left
check "exits 0" "$(is "$status" 0)"
check "600 s less 100 s gone and the 120 s reserve" "$(near "$out" 380)"
check "reads the jobs of attempt 2 of run 4711" \
  "$(contains "$(cat "$work/curl.args")" "https://api.example/repos/o/r/actions/runs/4711/attempts/2/jobs?per_page=100")"
check "the token is on curl's standard input" "$(is "$(cat "$work/curl.stdin")" "Authorization: Bearer t0ken")"
check "and on no argument" "$(is "$(contains "$(cat "$work/curl.args")" t0ken)" false)"
left RESERVE_SECONDS=0
check "a reserve of 0 leaves 500 s" "$(near "$out" 500)"
left JOB_MINUTES= JOB_TIMEOUT_MINUTES=15
check "JOB_TIMEOUT_MINUTES stands where JOB_MINUTES is unset" "$(near "$out" 680)"

echo "case: a job past its limit less the reserve has no time left"
STUB_JOBS=$(jobs "$(date -u -d '-590 seconds' +%Y-%m-%dT%H:%M:%SZ)")
left
check "exits 0 with a number of 0 or less" "$(is "$status $([ "$out" -le 0 ] && echo spent)" "0 spent")"

echo "case: refusals, each naming its cause"
left STUB_CURL_EXIT=22
check "a refused request exits 1" "$(is "$status" 1)"
check "  naming the request" "$(contains "$err" "GET /repos/o/r/actions/runs/4711/attempts/2/jobs?per_page=100 failed")"
left CHECK_RUN_ID=79
check "a list with no such job exits 1" "$(is "$status" 1)"
check "  naming the check run" "$(contains "$err" "name no one started job whose check run is 79")"
STUB_JOBS=$(jq -c '.jobs += [.jobs[1]]' <<< "$(jobs 2026-01-01T00:00:00Z)") left
check "a list naming it twice exits 1" "$(is "$status" 1)"
STUB_JOBS=$(jq -c '.jobs[1].started_at = null' <<< "$(jobs 2026-01-01T00:00:00Z)") left
check "a job with no start exits 1" "$(is "$status $(contains "$err" "check run is 77")" "1 true")"
STUB_JOBS='not json' left
check "an answer that is no jobs list exits 1" "$(is "$status" 1)"
left JOB_MINUTES=ten
check "a malformed limit exits 1, naming it" "$(is "$status $(contains "$err" "timeout-minutes is \"ten\"")" "1 true")"
left RESERVE_SECONDS=-5
check "a malformed reserve exits 1, naming it" "$(is "$status $(contains "$err" "RESERVE_SECONDS is \"-5\"")" "1 true")"
left CHECK_RUN_ID=x
check "a malformed check run exits 1, naming it" "$(is "$status $(contains "$err" "CHECK_RUN_ID is \"x\"")" "1 true")"
left GITHUB_TOKEN=
check "no token exits 1, naming it" "$(is "$status $(contains "$err" "GITHUB_TOKEN is unset or empty")" "1 true")"

summary "job-time-left.sh reads the job's start from the API and prints the time left before its limit, less the reserve"
