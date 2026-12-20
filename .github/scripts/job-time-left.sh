#!/usr/bin/env bash
# job-time-left.sh: prints the whole seconds left before this job's own timeout-minutes, less a
# reserve for what GitHub runs after the job's last step (the post steps, among them setup-bazel's
# remote-cache drain of up to 60 s, the containers' stop and Complete job). A step that does
# optional work after a job's required steps reads it to end that work before the limit, since a
# job its limit cancels is `cancelled`, whatever the optional step's continue-on-error says.
#
# It reads the job's start, started_at, from GitHub's API: the job of this run attempt whose check
# run is CHECK_RUN_ID. A step of a container job (test-browser) cannot read the runner's process
# tree, which gh-read.sh reads the start from, so this reads the API in every job alike, with curl
# and jq, which the hosted runners and the browser image both carry.
#
# Its inputs, from the environment:
#   GITHUB_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_API_URL
#                     as Actions sets them; the job needs actions: read;
#   CHECK_RUN_ID      the job's check run, ${{ job.check_run_id }};
#   JOB_MINUTES       the job's timeout-minutes, else JOB_TIMEOUT_MINUTES;
#   RESERVE_SECONDS   the reserve, 120 by default.
# It prints one whole number, which is 0 or less once the reserve has begun, and exits 0. It exits
# 1, naming why on stderr, when an input is missing or malformed, or when the API does not name
# the job's start.
#
# Its test is job-time-left.test.sh beside it.
set -euo pipefail

fail() {
  echo "job-time-left.sh: $*" >&2
  exit 1
}

minutes=${JOB_MINUTES:-${JOB_TIMEOUT_MINUTES:-}} reserve=${RESERVE_SECONDS:-120}
for name in GITHUB_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_RUN_ATTEMPT CHECK_RUN_ID; do
  [ -n "${!name:-}" ] || fail "$name is unset or empty"
done
[[ $minutes =~ ^[1-9][0-9]*$ ]] || fail "the job's timeout-minutes is \"$minutes\" (JOB_MINUTES, else JOB_TIMEOUT_MINUTES), not whole minutes"
[[ $reserve =~ ^[0-9]+$ ]] || fail "RESERVE_SECONDS is \"$reserve\", not whole seconds"
[[ $CHECK_RUN_ID =~ ^[1-9][0-9]*$ ]] || fail "CHECK_RUN_ID is \"$CHECK_RUN_ID\", not a check run id"

path="/repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/attempts/$GITHUB_RUN_ATTEMPT/jobs?per_page=100"
# The token goes to curl on its standard input, never on its command line.
answer=$(curl -fsS --max-time 20 -H @- -H "Accept: application/vnd.github+json" \
  "${GITHUB_API_URL:-https://api.github.com}$path" <<< "Authorization: Bearer $GITHUB_TOKEN") ||
  fail "GET $path failed"
started=$(jq -r --arg id "$CHECK_RUN_ID" \
  '[.jobs[]? | select((.check_run_url // "") | endswith("/" + $id)) | .started_at // empty] | if length == 1 then .[0] else "" end' \
  <<< "$answer") || fail "GET $path answered no jobs list"
[ -n "$started" ] || fail "the jobs of attempt $GITHUB_RUN_ATTEMPT of run $GITHUB_RUN_ID name no one started job whose check run is $CHECK_RUN_ID"
start=$(date -u -d "$started" +%s) || fail "the job's started_at, \"$started\", is no time"
echo $((start + minutes * 60 - reserve - $(date -u +%s)))
