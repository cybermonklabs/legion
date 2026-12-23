#!/usr/bin/env bash
set -euo pipefail

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the pull request event payload}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
main_sha=${GITHUB_SHA:?GITHUB_SHA must name the commit of main the job checked out}
output=${GITHUB_OUTPUT:?GITHUB_OUTPUT must name the file of the step outputs}
head_checkout=${1:?usage: private-names-text-rules.sh <head checkout>}
number=$(jq -er '.pull_request.number' "$event")
head=$(jq -er '.pull_request.head.sha' "$event")
paths=(.github/workflows/pr-title.yaml .github/scripts/check-pr-text.sh .github/scripts/check-private-names.sh
  .github/scripts/gh-read.sh)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

decide() {
  local applies="every rule, from main's copy"
  [ "$1" = no ] || applies="the list alone"
  echo "private-names-text-rules: $2, so the text step applies $applies"
  echo "list_only=$1" >> "$output"
  exit 0
}

if jq -e '.changes.base' "$event" > /dev/null; then
  decide no "the edit of #$number changes its base"
fi

default_branch=$(jq -r '.repository.default_branch // "main"' "$event")
base_ref=$(jq -r '.pull_request.base.ref // ""' "$event")
if [ "$base_ref" != "$default_branch" ]; then
  decide no "the base of #$number is ${base_ref:-unnamed in the event}, not $default_branch: the comparison with main does not establish the companion run's copies of the four files"
fi

if ! merge_base=$(gh api "repos/$repository/compare/$main_sha...$head?per_page=1" \
  --jq '.merge_base_commit.sha' 2> "$work/error") || ! [[ $merge_base =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]]; then
  decide no "GitHub's compare of main's $main_sha with the head $head named no merge base ($(head -n 1 "$work/error"))"
fi
git init -q --bare "$work/base.git"
if ! git -C "$work/base.git" fetch -q --depth 1 --filter=blob:none --no-tags \
  "${GITHUB_SERVER_URL:-https://github.com}/$repository" "$merge_base" 2> "$work/error"; then
  decide no "the merge base $merge_base could not be fetched ($(head -n 1 "$work/error"))"
fi
for path in "${paths[@]}"; do
  base_entry=$(GIT_NO_LAZY_FETCH=1 git -C "$work/base.git" ls-tree "$merge_base" -- "$path" 2> /dev/null) || base_entry=
  head_entry=$(GIT_NO_LAZY_FETCH=1 git -C "$head_checkout" ls-tree "$head" -- "$path" 2> /dev/null) || head_entry=
  if [ -z "$base_entry" ] || [ "$base_entry" != "$head_entry" ]; then
    decide no "#$number changes $path against its merge base with main, $merge_base"
  fi
done

# shellcheck disable=SC2016 # $owner, $repo and $number are GraphQL's variables, not the shell's
query='query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) { pullRequest(number: $number) { mergeable } } }'
if ! mergeable=$(gh api graphql -f query="$query" -f owner="${repository%%/*}" -f repo="${repository#*/}" \
  -F number="$number" --jq '.data.repository.pullRequest.mergeable' 2> "$work/error"); then
  decide no "GitHub's mergeable state of #$number could not be read ($(head -n 1 "$work/error"))"
fi
if [ "$mergeable" != MERGEABLE ]; then
  decide no "GitHub reads #$number as ${mergeable:-no mergeable state}, not MERGEABLE, so it may start no pull_request run for the edit"
fi

if ! message=$(git -C "$head_checkout" log -1 --no-mailmap --no-show-signature --format=%B "$head" 2> "$work/error"); then
  decide no "the head commit's message could not be read ($(head -n 1 "$work/error"))"
fi
skip=$(grep -o -i -m 1 -E '\[(skip ci|ci skip|no ci|skip actions|actions skip)\]|^skip-checks: ?true$' <<< "$message" || true)
if [ -n "$skip" ]; then
  decide no "the head commit's message holds ${skip%%$'\n'*}, so GitHub starts no pull_request run for the edit"
fi
decide yes "#$number changes none of ${paths[*]} against its merge base with main, $merge_base; GitHub reads it as MERGEABLE; and its head commit's message holds no skip annotation"
