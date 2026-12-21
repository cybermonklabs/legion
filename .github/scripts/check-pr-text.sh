#!/usr/bin/env bash
# The title becomes the squash commit subject: release versioning reads it, and a CI skip marker
# would stop the main push workflows. Read the current title because an older run at the same head
# could otherwise post a pass after a title edit failed. Never put the title in the log.
set -euo pipefail
set +x

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the pull request event payload}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
if ! number=$(jq -er '.pull_request.number | select(type == "number" and . > 0 and floor == .)' "$event" 2> /dev/null); then
  echo '::error::the event payload carries no pull request number' >&2
  exit 1
fi

read_title() {
  # Keep the rate-limit helper's diagnostics, not API error text that may quote returned data.
  gh api graphql -f 'query=query PrTitle($owner: String!, $repo: String!, $number: Int!) {
    repository(owner: $owner, name: $repo) { pullRequest(number: $number) { title } }
  }' -f "owner=${repository%%/*}" -f "repo=${repository#*/}" -F "number=$number" 2> /dev/null
}
if ! response=$(gh_wait_reset read_title); then
  echo "::error::GitHub's GraphQL API could not read the title of #$number" >&2
  exit 1
fi
if ! title=$(jq -er '.data.repository.pullRequest.title | strings' <<< "$response" 2> /dev/null | tr -d '\000'); then
  echo "::error::GitHub's GraphQL API returned no title for #$number" >&2
  exit 1
fi

status=0
if ! grep -qE '^[a-z]+(\([^)]+\))?!?: .+' <<< "$title"; then
  echo '::error::PR title must be a conventional commit subject (type(scope): summary). Squash merges use the title as the commit subject, and release versioning reads that subject.' >&2
  status=1
fi
if grep -qiE '\[(skip ci|ci skip|no ci|skip actions|actions skip)\]' <<< "$title"; then
  echo '::error::PR title holds a CI skip marker ([skip ci], [ci skip], [no ci], [skip actions] or [actions skip]). GitHub would not start the main push workflows for the squash commit.' >&2
  status=1
fi
exit "$status"
