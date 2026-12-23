#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the event payload}
event_name=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
if [ "$event_name" != merge_group ]; then
  echo "$event"
  exit 0
fi

head_ref=$(jq -r '.merge_group.head_ref // ""' "$event")
if ! [[ $head_ref =~ ^(refs/heads/)?gh-readonly-queue/.+/pr-([0-9]+)-[0-9a-f]{40}$ ]]; then
  echo "::error::merge_group.head_ref '$head_ref' names no queued pull request (want refs/heads/gh-readonly-queue/<base>/pr-<number>-<40 hex>)" >&2
  exit 1
fi
number=${BASH_REMATCH[2]}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
temp=${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the runner}

entries=$("$script_dir/merge-group-entries.sh" "$number")

while read -r -u 3 _ pull; do
  payload="$temp/pull-request-event-$pull.json"
  answer="$temp/pull-request-$pull.json"
  request="$temp/pull-request-request-$pull.json"
  # shellcheck disable=SC2016 # $owner, $repo and $number are GraphQL's and jq's variables
  jq -n --arg owner "${repository%%/*}" --arg repo "${repository#*/}" --argjson number "$pull" '{
    operationName: "QueuedPull",
    query: "query QueuedPull($owner: String!, $repo: String!, $number: Int!) { repository(owner: $owner, name: $repo) { pullRequest(number: $number) { number baseRefOid headRefOid } } }",
    variables: {owner: $owner, repo: $repo, number: $number}}' > "$request"
  gh_wait_reset gh api graphql --input "$request" > "$answer"
  if ! jq -e --argjson number "$pull" '.data.repository.pullRequest
      | {pull_request: {number, base: {sha: .baseRefOid}, head: {sha: .headRefOid}}, number: $number}
      | select((.pull_request.base.sha | type) == "string" and (.pull_request.head.sha | type) == "string")' \
    "$answer" > "$payload"; then
    echo "::error::GitHub's GraphQL API answered no base and head sha for #$pull, a pull request the merge group of #$number lands" >&2
    exit 1
  fi
  echo "$payload"
done 3<<<"$entries"
