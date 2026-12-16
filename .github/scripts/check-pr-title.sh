#!/usr/bin/env bash
# Requires a pull request's title to be a conventional commit subject (`type(scope): summary`, the
# scope and a `!` optional): squash merges use the title as main's commit subject, and the release
# workflows version from conventional subjects; this repository's squash merges write an empty
# body, so the title is the only text they read. A refusal prints no title text, so a title that
# names a customer stays out of the public job log.
#
# It reads the pull request's number from the event payload GitHub writes to GITHUB_EVENT_PATH; a
# payload that carries no pull request is refused. The title it reads through GitHub's GraphQL API
# (GH_TOKEN, GITHUB_REPOSITORY), whose budget is its own, apart from the REST budget the rest of CI
# spends. It reads the title as the pull request has it now, not as the payload has it:
# `.github/workflows/ci.yaml#pr-title` job checks at a push and can finish long after a later
# edit's pr-title.yaml run, and both carry pr-title on the head, so a check of the push's own title
# would report a pass over the edit's refusal. The read goes through gh-read.sh's gh_wait_reset,
# which waits out a spent budget within the JOB_TIMEOUT_MINUTES both jobs that run this script set,
# and fails by name past it; a read GitHub does not answer, or answers with no title, is refused by
# name.
#
# It exits 0 for a conventional title, and 1 for any other title, payload or read.
#
# Usage: GITHUB_EVENT_PATH=<payload> GITHUB_REPOSITORY=<owner>/<repo> .github/scripts/check-pr-title.sh
# CI runs it through pr-title-check.sh in `.github/workflows/ci.yaml#pr-title` job, at every push to
# a pull request that is not a draft, when a draft is marked ready, and on the merge queue's group,
# and in pr-title.yaml when a pull request is edited, the event ci.yaml does not run on. Its tests
# are in check-pr-title.test.sh.
set -euo pipefail

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the pull request event payload}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
script_dir=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

number=$(jq -r '.pull_request.number // empty' "$event" 2> /dev/null || true)
if ! [[ $number =~ ^[0-9]+$ ]]; then
  echo "::error::the event payload carries no pull request" >&2
  exit 1
fi

# shellcheck disable=SC2016 # $owner, $repo and $number are GraphQL's variables, not the shell's
jq -n --arg owner "${repository%%/*}" --arg repo "${repository#*/}" --argjson number "$number" '{
  operationName: "PrTitle",
  query: "query PrTitle($owner: String!, $repo: String!, $number: Int!) { repository(owner: $owner, name: $repo) { pullRequest(number: $number) { title } } }",
  variables: {owner: $owner, repo: $repo, number: $number}}' > "$work/request.json"
if ! gh_wait_reset --stderr "$work/gh-error" gh api graphql --input "$work/request.json" \
  > "$work/answer.json"; then
  echo "::error::GitHub's GraphQL API did not answer the PrTitle read of #$number" \
    "($(head -n 1 "$work/gh-error")), so its title cannot be checked" >&2
  exit 1
fi
if ! jq -e '.data.repository.pullRequest.title | type == "string"' "$work/answer.json" > /dev/null 2>&1; then
  echo "::error::GitHub's GraphQL API answered no title for #$number" >&2
  exit 1
fi
jq -r '.data.repository.pullRequest.title' "$work/answer.json" > "$work/title"
if ! grep -qE '^[a-z]+(\([^)]+\))?!?: .+' "$work/title"; then
  echo "::error::PR title must be a conventional commit subject (type(scope): summary). Squash merges use the PR title as the commit subject, and the release workflows version from conventional subjects — this repository's squash merges write an empty body, so the title is the only text they read."
  exit 1
fi
