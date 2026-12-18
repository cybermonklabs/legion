#!/usr/bin/env bash
# pr-state: what a pull request's gate is decided from, read from GitHub when the run decides, not
# from the copy its event carries (dispatch://INFRA-7964/spec#b-r-ci-gate). The `gate` job of
# .github/workflows/ci.yaml runs it first on each pull_request run (gate.sh), and
# .github/workflows/ci-approved.yaml after an approval; .github/scripts/ci-targets/gate.py decides
# from what it writes, and cancel-runs.sh cancels from runs.json.
#
# It writes, under <dir>:
#   pr-state.json   one GraphQL read: the pull request's head, labels, review decision (GitHub's
#                   reading of its required review, which this repository keeps through later
#                   pushes), draft flag and state; or {"unread": true, "why": ...} where the read
#                   failed or answered less than all of it, and the run then tests as with no gate.
#   runs.json       one read: the runs of ci.yaml on the pull request's branch, of the pull_request
#                   event, this repository and this pull request, each with its head, status and
#                   attempt; or {"unread": true, "why": ...}.
#   head-runs.json  with --head-runs, or where the pull request carries merge-window:held, and where
#                   both reads above answered: each plain ci-ok verdict at the current head of a run
#                   in runs.json, the newest attempt's (one read, `filter=latest`), with its
#                   conclusion; and each other run of runs.json at that head with its gate decision,
#                   read from the gate.json of its current attempt's ci-gate-<attempt> artifact
#                   (never an earlier attempt's, which a re-run's gate replaces), else null; no
#                   verdict and no run, with no read, where runs.json lists no other run at that head
#                   and no hold stands; or {"unread": true, "why": ...}.
# Its API calls: two, and where it reads head-runs.json, with another run at the head or a hold, one
# more and, for each other run of the head, its current attempt's ci-gate-<attempt> download (one
# call where it has none, two where it has one). A gate decision of a completed attempt does not
# change, so it is kept under <dir>/gate-cache and not fetched again.
#
# Inputs, from the environment: GH_TOKEN, GITHUB_REPOSITORY, GITHUB_EVENT_PATH (a pull_request or
# pull_request_review event), GITHUB_RUN_ID, and JOB_TIMEOUT_MINUTES for gh-read.sh's wait. A read
# that fails writes its unread record and a warning, and exits 0; a missing input exits 1.
#
# Usage: pr-state.sh [--head-runs] <dir>
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/../gh-read.sh"

# The App that posts the jobs' check runs of a workflow (github-actions), which main's ruleset
# requires ci-ok from, and the label that makes the head's verdicts due.
ACTIONS_APP=15368
HELD_LABEL=merge-window:held

head_runs=
if [ "${1:-}" = --head-runs ]; then
  head_runs=yes
  shift
fi
if [ "$#" -ne 1 ]; then
  echo "usage: $0 [--head-runs] <dir>" >&2
  exit 2
fi
out=$1
for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_EVENT_PATH GITHUB_RUN_ID; do
  [ -n "${!input:-}" ] || {
    echo "::error::pr-state.sh needs $input in its environment" >&2
    exit 1
  }
done
mkdir -p "$out/gate-cache"

number=$(jq -r '.pull_request.number // empty' "$GITHUB_EVENT_PATH")
branch=$(jq -r '.pull_request.head.ref // empty' "$GITHUB_EVENT_PATH")
if ! [[ $number =~ ^[1-9][0-9]*$ ]] || [ -z "$branch" ]; then
  echo "::error::pr-state.sh: the event payload names no pull request number and head branch" >&2
  exit 1
fi

# unread <file> <why>: the record of a read that did not answer, and its warning.
unread() {
  jq -n --arg why "$2" '{unread: true, why: $why}' > "$out/$1"
  echo "::warning::pr-state.sh: $1: $2" >&2
}

query='query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      headRefOid isDraft state reviewDecision
      labels(first: 100) { totalCount nodes { name } }
    }
  }
}'
state=
if answer=$(gh_read gh api graphql -f query="$query" -f owner="${GITHUB_REPOSITORY%%/*}" \
  -f name="${GITHUB_REPOSITORY#*/}" -F number="$number"); then
  if state=$(jq -e -c '.data.repository.pullRequest
    | select(.headRefOid | type == "string" and test("^[0-9a-f]{40}$"))
    | select(.labels.totalCount == (.labels.nodes | length))
    | {head: .headRefOid, draft: .isDraft, state: .state, review_decision: .reviewDecision,
       labels: [.labels.nodes[].name]}' <<< "$answer" 2> /dev/null); then
    printf '%s\n' "$state" > "$out/pr-state.json"
  else
    state=
    unread pr-state.json "GitHub's answer for pull request $number names no head, or fewer labels than it holds"
  fi
else
  unread pr-state.json "GitHub did not answer the read of pull request $number (gh-read.sh exit $?)"
fi

runs=
if answer=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=pull_request&per_page=100&branch=$(jq -rn --arg b "$branch" '$b | @uri')"); then
  if runs=$(jq -e -c --argjson number "$number" --arg repo "$GITHUB_REPOSITORY" '[.workflow_runs[]
      | select(.head_repository.full_name == $repo and any(.pull_requests[]?; .number == $number))
      | {id, head_sha, status, run_attempt}]' <<< "$answer" 2> /dev/null); then
    printf '%s\n' "$runs" > "$out/runs.json"
  else
    runs=
    unread runs.json "GitHub's list of ci.yaml runs on $branch is no list of runs"
  fi
else
  unread runs.json "GitHub did not answer the list of ci.yaml runs on $branch (gh-read.sh exit $?)"
fi

held=
if [ -n "$state" ] && jq -e --arg held "$HELD_LABEL" '.labels | index($held)' <<< "$state" > /dev/null; then held=yes; fi
[ -n "$head_runs$held" ] || exit 0
if [ -z "$state" ] || [ -z "$runs" ]; then
  unread head-runs.json "the pull request's state or its runs could not be read, so its head's runs are not"
  exit 0
fi
head=$(jq -r '.head' <<< "$state")
listed=$(jq -r --arg head "$head" --argjson self "$GITHUB_RUN_ID" \
  '.[] | select(.head_sha == $head) | if .id == $self then (select(.run_attempt > 1) | [.id, .run_attempt - 1, "completed"])
    else [.id, .run_attempt, .status] end | @tsv' <<< "$runs")
# Under a hold the verdicts are read even at a head no other run has: an earlier attempt of this
# run may have posted the pass that the hold must fail.
if [ -z "$listed$held" ]; then
  jq -n '{verdicts: [], runs: []}' > "$out/head-runs.json"
  exit 0
fi

if ! checks=$(gh_read gh api "repos/$GITHUB_REPOSITORY/commits/$head/check-runs?check_name=ci-ok&filter=latest&per_page=100"); then
  unread head-runs.json "GitHub did not answer the read of $head's ci-ok check runs (gh-read.sh exit $?)"
  exit 0
fi
verdicts=$(jq -c --argjson app "$ACTIONS_APP" --argjson runs "$runs" '[.check_runs[]
  | select(.app.id == $app and .status == "completed")
  | {run: (.details_url // "" | capture("/actions/runs/(?<run>[0-9]+)/")? | .run | tonumber), conclusion}
  | select(.run as $run | $runs | any(.id == $run))]' <<< "$checks")

# decision <run> <attempt> <status>: the gate decision that attempt's ci-gate-<attempt> artifact
# records, or null where it records none (no artifact: another label's run, or a gate job that has
# not uploaded yet).
decision() {
  local cache="$out/gate-cache/$1-$2.json" record='{}' dir
  if [ -f "$cache" ]; then
    record=$(< "$cache")
  else
    dir=$(mktemp -d "$out/gate-cache/download.XXXXXX")
    if gh_wait_reset gh run download "$1" --repo "$GITHUB_REPOSITORY" --name "ci-gate-$2" --dir "$dir" > /dev/null 2>&1 &&
      [ -f "$dir/gate.json" ]; then
      record=$(jq -c '{run_id, run_attempt, decision}' "$dir/gate.json" 2> /dev/null || echo '{}')
    fi
    if [ "$record" = '{}' ] && [ "$1" = "$GITHUB_RUN_ID" ]; then
      job=$(gh_wait_reset gh api "repos/$GITHUB_REPOSITORY/actions/runs/$1/attempts/$2/jobs?per_page=100" \
        --jq '.jobs[] | select(.name == "gate") | .id' 2> /dev/null) || job=
      if [ -n "$job" ] && gh_wait_reset gh api "repos/$GITHUB_REPOSITORY/actions/jobs/$job/logs" > "$dir/log" 2> /dev/null; then
        record=$("$script_dir/gate.py" record --log "$dir/log" --run-id "$1" --run-attempt "$2" 2> /dev/null |
          jq -c '{run_id, run_attempt, decision}' 2> /dev/null) || record='{}'
      fi
    fi
    rm -rf "$dir"
    # Only an attempt that ended keeps its record: a running one may upload its own yet.
    if [ "$3" = completed ]; then printf '%s\n' "$record" > "$cache"; fi
  fi
  jq -c --arg run "$1" --arg attempt "$2" \
    'if (.run_id | tostring) == $run and (.run_attempt | tostring) == $attempt then .decision else null end' <<< "$record"
}

others='[]'
while IFS=$'\t' read -r id attempt status; do
  [ -n "$id" ] || continue
  made=$(decision "$id" "$attempt" "$status")
  others=$(jq -c --argjson id "$id" --arg status "$status" --argjson decision "$made" \
    '. + [{id: $id, status: $status, decision: $decision}]' <<< "$others")
done <<< "$listed"
jq -n --argjson verdicts "$verdicts" --argjson runs "$others" '{verdicts: $verdicts, runs: $runs}' > "$out/head-runs.json"
