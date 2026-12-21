#!/usr/bin/env bash
# Decides whether .github/workflows/private-names.yaml's text step applies the deployment's list
# alone (check-pr-text.sh's list-only mode) to an edit of a pull request's title or body, writes
# `list_only=yes` or `list_only=no` to GITHUB_OUTPUT, and prints one line that says why.
#
# On such an edit pr-title.yaml's job applies the title rule and rules 1 to 3 of
# check-private-names.sh, with the copies of pr-title.yaml, check-pr-text.sh,
# check-private-names.sh and gh-read.sh in the pull request's merge commit. So the list alone is
# enough only where the edit changes no base, those copies are main's and that job runs for the edit:
#   * the edit changes the title or the body and not the base: an edit that also changes the base
#     runs every rule, since it moves the base, and the comparison with main below establishes the
#     companion's copies only when the base is main;
#   * the pull request's base is main, the event's default branch (main where the event names
#     none): for a pull request into another branch, a legion/<KEY> join branch say, the merge
#     commit takes its copies from that branch and the head together, so the comparison with main
#     below does not establish which copies the companion runs;
#   * the pull request changes none of the four against its merge base with main: each path's git
#     tree entry, its mode and its blob, is the same at the head as at the merge base. A pull
#     request into main whose head is behind main and changes none of them passes, since its merge
#     commit takes main's copy of each. A symlink, a changed mode, a deleted file, and a read or a
#     fetch that fails each count as a change;
#   * GitHub starts a pull_request run for the edit: the pull request's mergeable state, read now,
#     is MERGEABLE, since GitHub runs no pull_request workflow for a pull request with a merge
#     conflict (https://docs.github.com/en/actions/writing-workflows/choosing-when-your-workflow-runs/events-that-trigger-workflows#pull_request),
#     and the head commit's message holds no skip annotation
#     (https://docs.github.com/en/actions/managing-workflow-runs-and-deployments/managing-workflow-runs/skipping-workflow-runs).
# Otherwise the text step applies every rule from main's copy, so a pull request that weakens the
# check, and an edit that GitHub gives no pull_request run, still meet main's rules 1 to 3.
#
# The merge base is the one GitHub's compare of main's commit (GITHUB_SHA, the commit of the job's
# trusted/ checkout) with the event's head names (merge_base_commit). That one commit is fetched at
# depth 1 with no blobs into a bare repository of this script's own, anonymously from
# GITHUB_SERVER_URL, as the repository is public; the head's entries are read from the head's
# checkout, the argument, which stays as it is. git reads the head's objects as data, and nothing
# it reads runs.
#
# Usage: GITHUB_EVENT_PATH=<payload> GITHUB_REPOSITORY=<owner>/<repo> GITHUB_SHA=<main's commit>
#   GITHUB_OUTPUT=<file> GH_TOKEN=<token> [GITHUB_SERVER_URL=<url>]
#   .github/scripts/private-names-text-rules.sh <head checkout>
# It exits 0 with a decision, a failed read's included. Any other exit writes none, and the text
# step then reads no `yes` and applies every rule. Its tests are in
# check-private-names-terms.test.sh.
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ci-log-guard.sh"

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

# decide <yes|no> <why>: writes the decision, says why, and ends the run.
decide() {
  local applies="every rule, from main's copy"
  [ "$1" = no ] || applies="the list alone"
  ci_log_guard echo "private-names-text-rules: $2, so the text step applies $applies"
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
