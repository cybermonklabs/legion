#!/usr/bin/env bash
# Check each pull request in queue order so a bad title on an earlier entry cannot escape the
# group's verdict. Read the member list on fd 3 so a check that reads stdin cannot consume it.
set -euo pipefail
shopt -s inherit_errexit
set +x
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

check_title() {
  local number=$1
  echo "pr-title: the title of #$number"
  if "$script_dir/check-pr-text.sh" "$number"; then
    return 0
  fi
  echo "::error::the title of #$number fails the check above" >&2
  return 1
}

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the event payload}
event_name=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
if [ "$event_name" != merge_group ]; then
  if ! number=$(jq -er '.pull_request.number | select(type == "number" and . > 0 and floor == .)' "$event" 2> /dev/null); then
    echo '::error::the event payload carries no pull request number' >&2
    exit 1
  fi
  check_title "$number"
  exit 0
fi

head_ref=$(jq -r '.merge_group.head_ref // ""' "$event")
if ! [[ $head_ref =~ ^(refs/heads/)?gh-readonly-queue/.+/pr-([1-9][0-9]*)-[0-9a-f]{40}$ ]]; then
  echo "::error::merge_group.head_ref '$head_ref' names no queued pull request (want refs/heads/gh-readonly-queue/<base>/pr-<number>-<40 hex>)" >&2
  exit 1
fi

# Read the whole range before checking any title: a failed range read gives no verdict.
entries=$("$script_dir/merge-group-entries.sh" "${BASH_REMATCH[2]}")
failed=0
while read -r -u 3 _ number; do
  check_title "$number" || failed=1
done 3<<<"$entries"
exit "$failed"
