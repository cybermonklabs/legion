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
# refs/heads/gh-readonly-queue/<base>/pr-<number>-<head sha>. The group lands every pull request
# whose squash commit lies between main's commit under the group and the group's head: its own and
# each entry ahead of it that has not merged yet, which the queue lands with this group when this
# group passes (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). So the script
# finds main's commit under the group with .github/scripts/edited-migrations-base.sh, which
# fetches it into the checkout with every commit above it, reads each commit of that range by the
# ` (#<number>)` its subject ends with, as main's queue squashes each pull request, and for each
# pull request writes a payload under RUNNER_TEMP in the shape check-pr-text.sh reads,
# {pull_request: {number, base: {sha}, head: {sha}}, number: <its number>}, the three things that
# script reads of a payload. A branch that names no pull request, a commit of the range whose
# subject names none, and a range that does not hold the pull request the branch names are each
# refused rather than guessed at, since a group checked against the wrong pull requests would
# report a `pr-title` about somebody else's text. It reads each pull request once, through GitHub's
# GraphQL API, whose budget is its own, as check-pr-text.sh reads the rest (that script's header
# says why); an answer that names no base and head sha is refused.
#
# Its inputs, from the step's env:
#   GITHUB_EVENT_NAME  the event, as Actions sets it.
#   GITHUB_EVENT_PATH  the payload Actions wrote for that event.
#   GITHUB_SHA         merge_group only: the group's head, the commit the run checked out.
#   GH_TOKEN           the job's github.token. merge_group only: it reads each pull request,
#                      through gh-read.sh's gh_wait_reset, which waits out a spent API budget
#                      (GraphQL's here) within the job's JOB_TIMEOUT_MINUTES and fails by name
#                      past it; the request is a file, so the call after a wait sends it again.
#   GITHUB_REPOSITORY  owner/repo, as Actions sets it. merge_group only.
#   RUNNER_TEMP        where the payloads it writes land. merge_group only.
#
# Every message goes to stderr, so stdout holds the paths and nothing else; a refusal is an
# ::error:: line there, which the runner annotates from either stream. A commit is named by its
# sha alone, never its subject.
#
# Run from the checkout: .github/scripts/find-pr-payload.sh
# Its tests are in find-pr-payload.test.sh, which ci.yaml's test job runs.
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
head=${GITHUB_SHA:?GITHUB_SHA must name the head of the group}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
temp=${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the runner}

# The base script's lines go to stderr as they come, and its exit, a refusal's among them, is this
# script's under set -e.
base=$(GITHUB_EVENT_NAME=merge_group GITHUB_SHA="$head" "$script_dir/edited-migrations-base.sh")
log=$(git log --reverse --format='%H %s' "$base..$head")
if [ -z "$log" ]; then
  echo "::error::the merge group of #$number holds no commit between main's commit under it, $base, and its head $head" >&2
  exit 1
fi
squash='\(#([0-9]+)\)$'
numbers=()
while read -r sha subject; do
  if ! [[ $subject =~ $squash ]]; then
    echo "::error::commit $sha of the merge group of #$number names no pull request: main's queue squashes each pull request into a commit whose subject ends with (#<number>), so this check cannot tell which pull requests the group lands" >&2
    exit 1
  fi
  numbers+=("${BASH_REMATCH[1]}")
done <<<"$log"
if [[ " ${numbers[*]} " != *" $number "* ]]; then
  echo "::error::the commits of the merge group of #$number name ${numbers[*]/#/#} and not #$number, the pull request its branch $head_ref names" >&2
  exit 1
fi

for pull in "${numbers[@]}"; do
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
done
