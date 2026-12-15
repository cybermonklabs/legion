#!/usr/bin/env bash
# The pull request payloads a check of a pull request's title reads, as files: their paths on
# stdout, one a line. pr-title-check.sh, the script `.github/workflows/ci.yaml#pr-title` job's
# check step runs, hands each path to check-pr-title.sh as GITHUB_EVENT_PATH, because one of the
# events that job runs on, a merge group, carries no pull request. pr-title.yaml runs on an edit
# alone, whose payload carries it, so that workflow reads the run's own GITHUB_EVENT_PATH and calls
# nothing here.
#
# A payload that is not a merge group's carries the pull request already, so for any other event
# the script prints GITHUB_EVENT_PATH and reads nothing. A merge_group payload carries no pull
# request, only the queue branch the group runs on,
# refs/heads/gh-readonly-queue/<base>/pr-<number>-<head sha>. The group lands its own pull request
# and each entry ahead of it that has not merged yet, which .github/scripts/merge-group-entries.sh
# lists from the squash commits between main's commit under the group and the group's head (its
# header says how, and which ranges it refuses). For each of those pull requests, oldest first,
# the script writes a payload under RUNNER_TEMP in the shape check-pr-title.sh reads,
# {pull_request: {number}}. A branch that names no pull request is refused before any read, and
# so is each range merge-group-entries.sh refuses, rather than guessed at, since a group checked
# against the wrong pull requests would report a `pr-title` about somebody else's title.
#
# Its inputs, from the step's env:
#   GITHUB_EVENT_NAME  the event, as Actions sets it.
#   GITHUB_EVENT_PATH  the payload Actions wrote for that event.
#   GITHUB_SHA         merge_group only: the group's head, the commit the run checked out, which
#                      merge-group-entries.sh reads.
#   RUNNER_TEMP        where the payloads it writes land. merge_group only.
#
# Every message goes to stderr, so stdout holds the paths and nothing else; a refusal is an
# ::error:: line there, which the runner annotates from either stream. A commit is named by its
# sha alone, never its subject. It exits 0 with the paths, and 1 for a branch that names no pull
# request and for each range merge-group-entries.sh refuses or cannot read.
#
# Run from the checkout: .github/scripts/find-pr-payload.sh
# Its tests are in find-pr-payload.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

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
temp=${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the runner}

# Each pull request the group lands, oldest first, as `<sha> <number>`. merge-group-entries.sh's
# lines go to stderr as they come; on a refusal it exits 1, and so does this script, under set -e.
entries=$("$script_dir/merge-group-entries.sh" "$number")

# The lines come on fd 3, so no command inside the loop can take them as its stdin.
while read -r -u 3 _ pull; do
  payload="$temp/pull-request-event-$pull.json"
  jq -n --argjson number "$pull" '{pull_request: {number: $number}}' > "$payload"
  echo "$payload"
done 3<<<"$entries"
