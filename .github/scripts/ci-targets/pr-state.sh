#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/../gh-read.sh"

ACTIONS_APP=15368
HELD_LABEL=merge-window:held

if [ "$#" -ne 1 ]; then
  echo "usage: $0 <dir>" >&2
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

unread() {
  jq -n --arg why "$2" '{unread: true, why: $why}' > "$out/$1"
  echo "::warning::pr-state.sh: $1: $2" >&2
}

query='query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      headRefOid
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
    | {head: .headRefOid, labels: [.labels.nodes[].name]}' <<< "$answer" 2> /dev/null); then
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

if [ -z "$state" ] || ! jq -e --arg held "$HELD_LABEL" '.labels | index($held)' <<< "$state" > /dev/null; then exit 0; fi
if [ -z "$runs" ]; then
  unread head-runs.json "the pull request's runs could not be read, so its head's runs are not"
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
  if [ "$3" = completed ]; then printf '%s\n' "$made" > "$cache"; fi
  printf '%s\n' "$made"
}

gate_job() {
  local answer
  answer=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$1/attempts/$2/jobs?per_page=100") || return 1
  jq -n -c 'input | [.jobs[] | select(.name == "gate") | .conclusion | strings] | first' <<< "$answer" 2> /dev/null
}

others='[]'
while IFS=$'\t' read -r id attempt status; do
  [ -n "$id" ] || continue
  readable=true
  if ! made=$(decision "$id" "$attempt" "$status"); then
    echo "::warning::pr-state.sh: head-runs.json: GitHub did not answer the download of run $id's gate record" >&2
    made=null readable=false
  fi
  ended=null
  if [ "$readable" = true ] && [ "$status" != completed ] && [ "$made" = null ]; then
    if ! ended=$(gate_job "$id" "$attempt"); then
      echo "::warning::pr-state.sh: head-runs.json: GitHub did not answer the read of run $id's jobs" >&2
      ended=null readable=false
    fi
  fi
  others=$(jq -c --argjson id "$id" --arg status "$status" --argjson decision "$made" --argjson gate_job "$ended" \
    --argjson read "$readable" '. + [{id: $id, status: $status, decision: $decision, gate_job: $gate_job, read: $read}]' <<< "$others")
done < <(jq -r --arg head "$head" --argjson self "$GITHUB_RUN_ID" \
  '.[] | select(.head_sha == $head and .id != $self) | [.id, .run_attempt, .status] | @tsv' <<< "$runs")
jq -n --argjson verdicts "$verdicts" --argjson runs "$others" '{verdicts: $verdicts, runs: $runs}' > "$out/head-runs.json"
