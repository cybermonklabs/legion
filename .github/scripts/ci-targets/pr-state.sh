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
#                   event, this repository and this pull request, each with its head, status,
#                   conclusion and attempt; or {"unread": true, "why": ...}.
#   head-runs.json  with --head-runs, or where the pull request carries merge-window:held, and where
#                   both reads above answered: each plain ci-ok verdict at the current head of a run
#                   in runs.json, the newest attempt's (one read, `filter=latest`), with its
#                   conclusion; and each other run of runs.json at that head with its status, its
#                   gate decision, read from the gate.json of the gate job its current attempt
#                   carries (decision, below), else null, for a run that ended, not skipped, with
#                   no such record how its jobs ended (gate_jobs, below), else null, and whether both
#                   reads answered (`read`); or {"unread": true, "why": ...}.
# Its API calls: two, and where it reads head-runs.json one more and, for each other run of the
# head, the download of its ci-gate-* artifacts (one call where it has none, two where it has one:
# a run holds one at most, since GitHub deletes a re-run job's artifacts of the attempt before),
# and one read of the jobs of a run that ended, not skipped, with no record. What a completed
# attempt recorded does not change, so it is kept under <dir>/gate-cache and not fetched again.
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
      | {id, head_sha, status, conclusion, run_attempt}]' <<< "$answer" 2> /dev/null); then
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

if ! checks=$(gh_read gh api "repos/$GITHUB_REPOSITORY/commits/$head/check-runs?check_name=ci-ok&filter=latest&per_page=100"); then
  unread head-runs.json "GitHub did not answer the read of $head's ci-ok check runs (gh-read.sh exit $?)"
  exit 0
fi
verdicts=$(jq -c --argjson app "$ACTIONS_APP" --argjson runs "$runs" '[.check_runs[]
  | select(.app.id == $app and .status == "completed")
  | {run: (.details_url // "" | capture("/actions/runs/(?<run>[0-9]+)/")? | .run | tonumber), conclusion}
  | select(.run as $run | $runs | any(.id == $run))]' <<< "$checks")

# decision <run> <attempt> <status>: the gate decision recorded by the gate job that the run's
# current attempt carries, or null where it recorded none (no artifact: another label's run, a run
# cancelled before its gate decided, or a gate job that has not uploaded yet). That gate job ran in
# the current attempt, which uploads ci-gate-<attempt>, or in an earlier one where the current
# attempt re-ran only failed jobs: GitHub deletes a re-run job's artifacts of the attempt before
# and keeps those of a job it does not re-run, so the newest ci-gate-<n>, n up to its attempt, that
# a run that ended holds is its gate's (#10525: run 50378409354's attempt 2 re-ran only ci-ok, kept
# attempt 1's gate, which decided unapproved, and uploaded no ci-gate-2). A run that has not ended
# reads its current attempt's alone: its gate may upload that yet. A record of another run, or of
# another attempt than its artifact, is none. gh says there is none in one of two lines: "no valid
# artifacts found to download" for a run with no artifact at all, and "no artifact matches any of
# the names or patterns provided" for a run with others (ci-targets, say) and no ci-gate-*. Fails
# where the download fails three times for any other reason, so an unread record is never read as
# no record.
decision() {
  local cache="$out/gate-cache/$1-$2.json" made=null dir err try found='' n
  if [ -f "$cache" ]; then
    cat "$cache"
    return 0
  fi
  dir=$(mktemp -d "$out/gate-cache/download.XXXXXX")
  err=$dir.err
  for try in 1 2 3; do
    if gh_wait_reset --stderr "$err" gh run download "$1" --repo "$GITHUB_REPOSITORY" --pattern 'ci-gate-*' --dir "$dir" > /dev/null; then
      found=yes
      break
    fi
    if grep -q -e 'no valid artifacts found to download' -e 'no artifact matches any of the names or patterns provided' "$err"; then
      found=no
      break
    fi
    [ "$try" -eq 3 ] || sleep $((try * ${GH_RETRY_SECONDS:-10}))
  done
  if [ -z "$found" ]; then
    echo "pr-state.sh: the download of run $1's ci-gate artifacts failed: $(head -n 1 "$err")" >&2
    rm -rf "$dir" "$err"
    return 1
  fi
  if [ "$found" = yes ]; then
    n=$2
    while [ "$3" = completed ] && [ "$n" -gt 1 ] && [ ! -f "$dir/ci-gate-$n/gate.json" ]; do n=$((n - 1)); done
    if [ -f "$dir/ci-gate-$n/gate.json" ]; then
      made=$(jq -c --arg run "$1" --arg attempt "$n" \
        'if (.run_id | tostring) == $run and (.run_attempt | tostring) == $attempt then .decision else null end' \
        "$dir/ci-gate-$n/gate.json" 2> /dev/null) || made=null
      [ -n "$made" ] || made=null
    fi
  fi
  rm -rf "$dir" "$err"
  # Only an attempt that ended keeps its record: a running one may upload its own yet.
  if [ "$3" = completed ]; then printf '%s\n' "$made" > "$cache"; fi
  printf '%s\n' "$made"
}

# gate_jobs <run> <attempt>: how that attempt's gate and targets jobs ended, null for a job it does
# not list, and how many of its test-* jobs started (took a runner or ran a step),
# {"gate": <conclusion>, "targets": <conclusion>, "tests_started": <n>}; fails where GitHub does
# not answer. Read only for a run that ended, not skipped, with no gate record, to show whether it
# tested: its gate cancelled or failed before its record (a gate cut at its timeout ends
# `cancelled`, and a failed one lets the tests run as with no gate, so the test jobs are counted),
# or its record's upload failed; and targets skips on a draft's event and another label's, whose
# new attempt would skip it again.
gate_jobs() {
  local cache="$out/gate-cache/$1-$2.jobs.json" answer
  if [ ! -f "$cache" ]; then
    answer=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$1/attempts/$2/jobs?per_page=100") || return 1
    jq -c '{gate: ([.jobs[] | select(.name == "gate") | .conclusion] | first),
            targets: ([.jobs[] | select(.name == "targets") | .conclusion] | first),
            tests_started: ([.jobs[] | select(.name | startswith("test-"))
                             | select(((.steps // []) | length) > 0 or (.runner_name // "") != "")] | length)}' \
      <<< "$answer" > "$cache.part" && mv "$cache.part" "$cache" || return 1
  fi
  cat "$cache"
}

# Each run's record, or `read: false` where its download or its jobs read failed: such a run may
# have tested, or test now, so the approval waits for it or starts nothing, and a hold's end counts
# it as testing while it runs (gate.py unread_going); the head's other runs are read as before.
others='[]'
while IFS=$'\t' read -r id attempt status conclusion; do
  [ -n "$id" ] || continue
  readable=true
  if ! made=$(decision "$id" "$attempt" "$status"); then
    echo "::warning::pr-state.sh: head-runs.json: GitHub did not answer the download of run $id's gate record" >&2
    made=null readable=false
  fi
  ended=null
  if [ "$readable" = true ] && [ "$status" = completed ] && [ "$made" = null ] && [ "$conclusion" != skipped ]; then
    if ! ended=$(gate_jobs "$id" "$attempt"); then
      echo "::warning::pr-state.sh: head-runs.json: GitHub did not answer the read of run $id's jobs" >&2
      ended=null readable=false
    fi
  fi
  others=$(jq -c --argjson id "$id" --arg status "$status" --argjson decision "$made" --argjson jobs "$ended" \
    --argjson read "$readable" '. + [{id: $id, status: $status, decision: $decision, jobs: $jobs, read: $read}]' <<< "$others")
done < <(jq -r --arg head "$head" --argjson self "$GITHUB_RUN_ID" \
  '.[] | select(.head_sha == $head and .id != $self) | [.id, .run_attempt, .status, (.conclusion // "")] | @tsv' <<< "$runs")
jq -n --argjson verdicts "$verdicts" --argjson runs "$others" '{verdicts: $verdicts, runs: $runs}' > "$out/head-runs.json"
