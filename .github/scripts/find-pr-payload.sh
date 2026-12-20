#!/usr/bin/env bash
# The pull request payloads a check of a pull request's text reads, as files: their paths on
# stdout, one a line. pr-title-check.sh, the script `.github/workflows/ci.yaml#pr-title` job's
# check step runs, hands each path to check-pr-text.sh as GITHUB_EVENT_PATH, because one of the
# events that job runs on, a merge group, carries no pull request. pr-title.yaml runs on an edit
# alone, whose payload carries it, so that workflow reads
# the run's own GITHUB_EVENT_PATH and calls nothing here.
#
# A payload that is not a merge group's carries the pull request already, so for any other event
# the script prints GITHUB_EVENT_PATH and reads nothing. A merge_group payload carries no pull
# request, only the queue branch the group runs on,
# refs/heads/gh-readonly-queue/<base>/pr-<number>-<head sha>. The group lands its own pull request
# and each entry ahead of it that has not merged yet, which .github/scripts/merge-group-entries.sh
# lists from the squash commits between main's commit under the group and the group's head (its
# header says how, and which ranges it refuses). For each of those pull requests, oldest first,
# the script writes a payload under RUNNER_TEMP in the shape check-pr-text.sh reads,
# {pull_request: {number, base: {sha}, head: {sha}}, number: <its number>}, of which that script
# reads the number and the head sha. A branch that names no pull request is refused before any read, and
# so is each range merge-group-entries.sh refuses, rather than guessed at, since a group checked
# against the wrong pull requests would report a `pr-title` about somebody else's text. It reads
# each pull request once, through GitHub's GraphQL API, whose budget is its own, as
# check-pr-text.sh reads the rest (that script's header says why); an answer whose number is not
# the one asked for, or whose base or head sha is not 40 hex digits, is refused.
#
# Its inputs, from the step's env:
#   GITHUB_EVENT_NAME  the event, as Actions sets it.
#   GITHUB_EVENT_PATH  the payload Actions wrote for that event.
#   GITHUB_SHA         merge_group only: the group's head, the commit the run checked out, which
#                      merge-group-entries.sh reads.
#   GH_TOKEN           the job's github.token. merge_group only: it reads each pull request,
#                      through gh-read.sh's gh_wait_reset, which waits out a spent API budget
#                      (GraphQL's here) within the job's JOB_TIMEOUT_MINUTES and fails by name
#                      past it; the request is a file, so the call after a wait sends it again.
#   GITHUB_REPOSITORY  owner/repo, as Actions sets it. merge_group only.
#   RUNNER_TEMP        where the payloads it writes land. merge_group only.
#
# Every message goes to stderr, so stdout holds the paths and nothing else; a refusal is an
# ::error:: line there, which the runner annotates from either stream. A commit is named by its
# sha alone, never its subject. It exits 0 with the paths; 1 for a branch that names no pull
# request, for each range merge-group-entries.sh refuses or cannot read, and for an answer of
# another number or with no base and head sha of 40 hex digits; and with gh_wait_reset's status
# when GitHub refused a read of a pull request (gh-read.sh's header lists those).
#
# Run from the checkout: .github/scripts/find-pr-payload.sh
# Its tests are in find-pr-payload.test.sh, which a test leg of ci.yaml runs.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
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
  { printf '%s' "merge_group.head_ref '$head_ref' names no queued pull request (want refs/heads/gh-readonly-queue/<base>/pr-<number>-<40 hex>)" | ci_log_command error || exit "$?"; }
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
  # check-pr-text.sh and pr-title-check.sh print the payload's number and head sha in the job's
  # log, so the number is the one asked for and the shas are 40 hex digits; test runs on a string
  # alone, since its error on any other value quotes the value.
  if ! jq -e --argjson number "$pull" 'def sha: type == "string" and test("^[0-9a-f]{40}$");
      .data.repository.pullRequest
      | select(.number == $number and (.baseRefOid | sha) and (.headRefOid | sha))
      | {pull_request: {number: $number, base: {sha: .baseRefOid}, head: {sha: .headRefOid}}, number: $number}' \
    "$answer" > "$payload"; then
    { printf '%s' "GitHub's GraphQL API answered #$pull, a pull request the merge group of #$number lands, with another number or with no base and head sha of 40 hex digits" | ci_log_command error || exit "$?"; }
    exit 1
  fi
  echo "$payload"
done 3<<<"$entries"
