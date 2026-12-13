#!/usr/bin/env bash
# Payload paths for pr-title-check.sh, one per pull request, oldest first. A pull_request
# event already carries its payload. A native merge group uses merge-group-entries.sh; TRAIN=true
# uses train-members.sh, whose third column distinguishes the integrated merge from the tested
# head. A train payload must retain that tested head even if the pull request has since moved.
#
# Inputs: GITHUB_EVENT_NAME and GITHUB_EVENT_PATH; for a group or train, GITHUB_SHA,
# GITHUB_REPOSITORY, RUNNER_TEMP and gh-read.sh's token/deadline inputs. A train also needs the
# base helper's event, ref and actor inputs. Payloads have number and pull_request.{number,
# base.sha,head.sha}, the shape check-pr-text.sh reads. Train metadata reads are batched by 100.
#
# Stdout holds paths only; diagnostics go to stderr. An unread member range or missing base/head
# fails rather than reporting a text verdict about another pull request. Other failures retain
# the member reader's or gh_wait_reset's status. Run inside the checkout.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the event payload}
event_name=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
if [ "${TRAIN:-}" = true ]; then
  repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
  temp=${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the runner}
  entries=$("$script_dir/train-members.sh")
  mapfile -t members <<<"$entries"
  work=$(mktemp -d "$temp/train-payloads.XXXXXX")
  trap 'rm -rf "$work"' EXIT
  for ((offset = 0; offset < ${#members[@]}; offset += 100)); do
    printf '%s\n' "${members[@]:offset:100}" | jq -Rn '[inputs | split(" ") | {head: .[0], number: (.[1] | tonumber)}]' > "$work/members.json"
    # shellcheck disable=SC2016 # GraphQL owns $owner and $repo.
    jq -n --arg owner "${repository%%/*}" --arg repo "${repository#*/}" --slurpfile members "$work/members.json" '{
      operationName: "TrainPulls",
      query: ("query TrainPulls($owner:String!,$repo:String!){repository(owner:$owner,name:$repo){" +
        ($members[0] | to_entries | map("p\(.key):pullRequest(number:\(.value.number)){number baseRefOid}") | join(" ")) + "}}"),
      variables: {owner: $owner, repo: $repo}}' > "$work/request.json"
    gh_wait_reset gh api graphql --input "$work/request.json" > "$work/answer.json"
    for ((i = 0; i < ${#members[@]} - offset && i < 100; i++)); do
      read -r tested pull _ <<<"${members[offset + i]}"
      payload="$temp/pull-request-event-$pull.json"
      if ! jq -e --arg key "p$i" --arg head "$tested" --argjson number "$pull" '
          select((.errors // [] | length) == 0) | .data.repository[$key]
          | select(.number == $number and (.baseRefOid | type == "string" and test("^[0-9a-f]{40}$")))
          | {pull_request: {number, base: {sha: .baseRefOid}, head: {sha: $head}}, number}' \
        "$work/answer.json" > "$payload"; then
        echo "::error::GitHub did not name a base sha for train member #$pull" >&2
        exit 1
      fi
      echo "$payload"
    done
  done
  exit 0
fi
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

# Each pull request the group lands, oldest first, as `<sha> <number>`. merge-group-entries.sh's
# lines go to stderr as they come; on a refusal it exits 1, and so does this script, under set -e.
entries=$("$script_dir/merge-group-entries.sh" "$number")

# The lines come on fd 3, so no command inside the loop can take them as its stdin.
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
