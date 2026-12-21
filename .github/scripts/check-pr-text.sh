#!/usr/bin/env bash
# Runs check-private-names.sh over a pull request's title, body, branch name and commits (each
# commit's message), and over every issue comment, review and review comment on it that a trusted
# author posted (see "Who counts" below).
# A commit's author and committer identify who made it (an account or an App), not text the change
# adds, so their names and emails are not read.
# The first four are as public as the tree: with this
# repository's squash settings (the pull request title, then a blank message), the title becomes
# main's commit subject; the release workflows' generated notes list merged titles; the branch
# name keeps showing on the pull request's page after the branch is deleted; and each commit's
# message stays public on the pull request's page. A comment, review or review comment is public
# on the pull request's page from the moment it is posted. A hit is reported as
# `title:<line>`, `body:<line>`, `branch:<line>`, `commits:<line>`, `comment:<id>:<line>`,
# `review:<id>:<line>` or `review-comment:<id>:<line>` (the id GitHub gives that issue comment,
# review or review comment), never its text. That run reads the third rule's form for a pull
# request's own text too (PRIVATE_NAME_BARE_HOSTS=yes): a host that ends in `.internal`, which a
# run over the tree passes (check-private-names.sh's header says why).
#
# It also requires the title to be a conventional commit subject (`type(scope): summary`, the
# scope and a `!` optional) that holds no CI skip marker: squash merges use the title as main's
# commit subject, the release workflows version from conventional subjects, and GitHub starts no
# push run of a commit whose message holds `[skip ci]` or its kin; this repository's squash merges
# write an empty body, so the title is the only text they read. That failure prints no title text
# either. A list-only run applies no title rule (THE MODES below).
#
# It reads the event payload GitHub writes to GITHUB_EVENT_PATH, never the step's environment,
# which the runner prints in the job log. A pull_request payload carries
# the pull request: its number, and the head sha the run checks, which is the head the event names
# rather than whatever head the pull request has by the time GitHub is read, since a push can land
# while the job runs and gets a run of its own. A payload without one is refused.
# The rest it reads with gh (GH_TOKEN, GITHUB_REPOSITORY) through GitHub's GraphQL API, whose
# budget is its own, apart from the REST budget the rest of CI spends (THE READ below says what it
# asks for and how it reads every page), each call through gh-read.sh's gh_wait_reset, which waits
# out a spent API budget (REST's or GraphQL's) within the JOB_TIMEOUT_MINUTES both jobs that run
# this script set, and fails by name past it. A commit list GraphQL lists short (past 1000
# commits) it reads with git, never through GitHub's REST API, from a clone of the base branch's
# commits and the pull request's head, refs/pull/<number>/head, read anonymously from
# GITHUB_SERVER_URL; git fetches and reads those commits as data, and nothing it fetches runs. A
# run over no more than 1000 commits clones nothing. A git read that fails is UNKNOWN, refused
# with exit 2. The title, body and branch name are the pull request's
# as it has them now, not the payload's: `.github/workflows/ci.yaml#pr-title` job checks at a push and can finish
# long after a later edit's pr-title.yaml run, and both carry pr-title on the head, so a check of
# the push's own text would report a pass over the edit's refusal. The commits are those from the
# base branch to the event's head, and the issue comments, reviews and review comments every one
# the pull request holds. GitHub reports a total for each list, and its count and its items can
# disagree for a moment while an item lands, or when the list changes between two pages of one
# read: such a list (the commits aside: THE READ below) is read again, whole, up to twice
# (READ AGAIN below), and one whose last read still disagrees is refused loudly here, naming the
# list, instead of silently scanning part of it; the next push or edit run and
# `.github/workflows/ci.yaml#pr-title` job's next run (ci.yaml says when it runs) read it again,
# and those runs' checks are the ones the merge reads. A NUL byte in any of them, which would make
# `grep -I` treat the file as binary and skip it, is stripped first.
#
# Usage: GITHUB_EVENT_PATH=<payload> GITHUB_REPOSITORY=<owner>/<repo> [GITHUB_SERVER_URL=<url>]
#   .github/scripts/check-pr-text.sh
# GITHUB_SERVER_URL (https://github.com by default, as Actions sets it) is where git clones
# <owner>/<repo> from. It exits 0 when the text passes, 1 on a finding or a refused GraphQL read,
# and 2 when its mode is refused, a git read is UNKNOWN, check-private-names.sh exits 2, or the
# check's report or the receipt cannot be read, built or written. A check that
# stops otherwise keeps its own code (a signal's, 126 when it cannot start, 1 when it stops
# partway), and none of those prints a receipt. A write of this script's own that a signal ends
# (141 for a closed pipe) keeps that signal's code: before the receipt, while it prints the report
# or the receipt, no receipt is printed; in the footer after it, the receipt already printed stands.
# CI runs it in `.github/workflows/ci.yaml#pr-title` job, through pr-title-check.sh, at every push to
# a pull request that is not a draft, when a draft is marked ready, and on the merge queue's group,
# where it runs over every pull request the group lands, which find-pr-payload.sh finds; that
# job's own check run carries the verdict as pr-title on each. It runs in pr-title.yaml when an
# edit changes a pull request's title or body, the one event ci.yaml does not run on, so an edit
# of the text is checked with no run of CI; its tests are in check-private-names.test.sh, and
# those of the term list in
# check-private-names-terms.test.sh.
# check-private-names.sh takes PRIVATE_NAME_TERMS, the deployment's own list,
# PRIVATE_NAME_PUBLIC_ONLY and GITHUB_EVENT_NAME from this script's environment, and
# PRIVATE_NAME_RULES from this script's mode. Those two jobs run a pull request's own workflow
# files, so they map no list and set PRIVATE_NAME_PUBLIC_ONLY=yes.
# .github/workflows/private-names.yaml runs main's copy of this script with the list, on each
# pull request's events, under the check name private-names, and list-only on an edit of the
# title or the body that changes no base, where private-names-text-rules.sh finds that the pull
# request is into main, changes neither pr-title.yaml nor this check's scripts against its merge
# base with main, and that GitHub runs pr-title.yaml for the edit; without the list there, a
# pull_request_target run, the script exits 2, and so does a list-only run on any event.
#
# THE MODES. With the list, a run applies the title rule and check-private-names.sh's four rules;
# public-only (PRIVATE_NAME_PUBLIC_ONLY=yes), the title rule and the first three, which that script
# spells; list-only (PR_TEXT_LIST_ONLY=yes), the fourth alone, the deployment's list, over the same
# text, through PRIVATE_NAME_RULES=terms. A list-only run beside PRIVATE_NAME_PUBLIC_ONLY=yes would
# apply no rule, so it is refused with exit 2, as a PR_TEXT_LIST_ONLY other than yes or no is,
# before anything is read.
#
# THE RECEIPT. Each run whose check reached its verdict prints one line once the check has run,
# `PR_TEXT_RECEIPT` and a JSON object: `mode` (with-list, no-list, public-only or list-only);
# `rules`, the rules the run applied, `title` for the title rule and check-private-names.sh's
# numbers for its rules (["title","1","2","3","4"], ["title","1","2","3"] or ["4"]);
# `pull_request` (its number); `head_sha` (the event's head); and `updated_at`, the pull request's
# updatedAt from the answer the run read its text from. The rules are read from what ran, not from
# the mode asked for: a run with the list that check-private-names.sh says read no term (an unset
# or empty list on a pull request's event, a review's or a run outside Actions, where it warns and
# keeps the other rules' exit) reports `no-list` and ["title","1","2","3"]. The check reached its
# verdict when it exits 0 or 1 and prints its closing line; a run that stops before the check, or
# whose check is refused with exit 2, is killed, does not start or stops partway, or whose report
# is lost, applied no rule as a whole and prints no receipt. A report this script cannot read, or a
# receipt it cannot write, ends the run with exit 2 and no receipt. It holds no text, no hash, no
# term and no key; a reading of the runs tells which edits a run covered from that line alone.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the pull request event payload}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
list_only=${PR_TEXT_LIST_ONLY:-no}
case $list_only in
  yes) mode=list-only name_rules=terms rules='["4"]' ;;
  no) mode=with-list name_rules=all rules='["title","1","2","3","4"]' ;;
  *)
    { printf '%s' 'check-pr-text: PR_TEXT_LIST_ONLY must be yes or no' | ci_log_command error || exit "$?"; }
    exit 2
    ;;
esac
if [ "${PRIVATE_NAME_PUBLIC_ONLY:-no}" = yes ]; then
  if [ "$list_only" = yes ]; then
    { printf '%s' 'check-pr-text: PR_TEXT_LIST_ONLY=yes and PRIVATE_NAME_PUBLIC_ONLY=yes: a' \
      " list-only run applies the deployment's list alone and a public-only run holds none, so the" \
      ' two together apply no rule' | ci_log_command error || exit "$?"; }
    exit 2
  fi
  mode=public-only rules='["title","1","2","3"]'
fi
script_dir=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/ci-log-guard.sh
source "$script_dir/ci-log-guard.sh"
text=$(mktemp -d)
work=$(mktemp -d)
trap 'rm -rf "$text" "$work"' EXIT

pull="$work/pull.json"
if ! jq -e '.pull_request' "$event" > "$pull"; then
  { printf '%s' 'the event payload carries no pull request' | ci_log_command error || exit "$?"; }
  exit 1
fi
number=$(jq -er '.number' "$pull")
head=$(jq -er '.head.sha' "$pull")

# THE READ. One GraphQL query, PrText, asks for the pull request's title, body and branch names;
# the message of each commit of GitHub's comparison of its base branch with the event's head; and
# its issue comments, reviews and review threads, each thread with its review comments. Every list
# comes as a page of 100 with its total, but a thread's comments come
# 20 to a thread at first, so that one answer holds at most 2,000 review comments however many
# threads anyone signed in opens. While a page says more follow, the same query is asked again for
# those lists alone, each from its own cursor, so a pull request with no more than 100 of each (and
# no thread of more than 20 comments) costs one call; a review thread's later comments are read 100
# at a time by the thread's id (ThreadComments). An answer that is no page of its list (no list of
# nodes, no whole-number total, or a next page with no cursor) is refused, naming the list; a list
# whose pages add up to other than its total is read again, whole, and refused, naming it, when
# its third read still does (READ AGAIN below); the commits are the one exception, below.
# GitHub's comparison takes a branch for its base, not a commit, so its commits run from the base
# branch as it now is to the event's head, not from the payload's base sha: the two give the same
# commits unless the head holds commits the base branch gained after that sha (the branch leaves
# out those, which are the base branch's own) or the base branch was rewritten (the branch adds
# those the pull request's page now lists too). Of 40 open pull requests read both ways on
# 2026-11-22, 39 listed the same commits in the same order; the 40th held more than 1000 commits,
# and GitHub's comparison lists no more than 1000 while it reports them all (pull request 4259 on
# 2026-11-22: 1000 listed of its 1872). So a comparison listed short of its total is read from git
# instead (THE COMMITS below), which lists every commit from the base branch to the event's head;
# one whose total is above 1000 is read no further than its first page, since its later pages
# cannot make it whole. A comparison GitHub cannot make is an error in its answer, which gh fails
# on, so it is refused as the read is.
read -r -d '' pr_query << 'GRAPHQL' || true
query PrText($owner: String!, $repo: String!, $number: Int!, $head: String!, $full: Boolean!,
  $commits: Boolean!, $commitsAfter: String, $comments: Boolean!, $commentsAfter: String,
  $reviews: Boolean!, $reviewsAfter: String, $threads: Boolean!, $threadsAfter: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      title @include(if: $full)
      body @include(if: $full)
      headRefName @include(if: $full)
      baseRefName @include(if: $full)
      updatedAt @include(if: $full)
      baseRef {
        compare(headRef: $head) @include(if: $commits) {
          commits(first: 100, after: $commitsAfter) {
            totalCount
            pageInfo { hasNextPage endCursor }
            nodes { message }
          }
        }
      }
      comments(first: 100, after: $commentsAfter) @include(if: $comments) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { fullDatabaseId body authorAssociation author { __typename } }
      }
      reviews(first: 100, after: $reviewsAfter) @include(if: $reviews) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { fullDatabaseId body authorAssociation author { __typename } }
      }
      reviewThreads(first: 100, after: $threadsAfter) @include(if: $threads) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes {
          id
          comments(first: 20) {
            totalCount
            pageInfo { hasNextPage endCursor }
            nodes { fullDatabaseId body authorAssociation author { __typename } }
          }
        }
      }
    }
  }
}
GRAPHQL
read -r -d '' thread_query << 'GRAPHQL' || true
query ThreadComments($thread: ID!, $after: String) {
  node(id: $thread) {
    ... on PullRequestReviewThread {
      comments(first: 100, after: $after) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { fullDatabaseId body authorAssociation author { __typename } }
      }
    }
  }
}
GRAPHQL
# graphql <answer> <operation> <variables>: asks GitHub's GraphQL API that operation with those
# variables (a JSON object) and writes the answer to <answer>, through gh_wait_reset, which waits
# out a spent GraphQL budget within the job's limit and calls once more, so the request is a file
# both calls send. An answer that carries any other error, which gh reports by failing, or a budget
# the helper could not wait for (its own ::error:: line names why), is refused by name.
graphql() {
  local answer=$1 operation=$2 variables=$3 query=$pr_query
  [ "$operation" = PrText ] || query=$thread_query
  jq -n --arg query "$query" --arg operation "$operation" --argjson variables "$variables" \
    '{query: $query, operationName: $operation, variables: $variables}' > "$work/request.json"
  if ! gh_wait_reset --stderr "$work/gh-error" gh api graphql --input "$work/request.json" \
    > "$answer"; then
    { printf '%s' "GitHub's GraphQL API did not answer the $operation read of #$number" \
      " ($(ci_log_first_line "$work/gh-error")), so its text cannot be checked" | ci_log_command error || exit "$?"; }
    exit 1
  fi
}
# is_page: whether a list's answer is a page of it: its nodes, a whole-number total, and whether
# more follow, with the cursor they follow from when they do.
page_defs='def is_page: type == "object" and (.nodes | type) == "array"
  and (.totalCount | type) == "number" and (.totalCount | floor) == .totalCount
  and (.pageInfo.hasNextPage | type) == "boolean"
  and (.pageInfo.hasNextPage == false or (.pageInfo.endCursor | type) == "string");'
# shellcheck disable=SC2016 # $asked, $answer, $list and $page are jq's variables, not the shell's
fold_round="$page_defs"'
def fold($list; $page):
  if ($asked[$list] | not) then .
  elif ($page | is_page) then
    .[$list].nodes += $page.nodes | .[$list].total = $page.totalCount
    | .[$list].pages += 1 | .[$list].more = $page.pageInfo.hasNextPage
    | .[$list].cursor = $page.pageInfo.endCursor
  else .[$list].broken = (.[$list].pages + 1) | .[$list].more = false
  end;
($answer[0].data.repository.pullRequest // {}) as $pr
| fold("commits"; $pr.baseRef.compare.commits)
| fold("comments"; $pr.comments)
| fold("reviews"; $pr.reviews)
| fold("threads"; $pr.reviewThreads)'
live="$work/live.json"
reads="$work/reads.json"
echo '{}' > "$reads"
read_lists() {
  local asked variables
  asked=$(jq -nc '{full: false, commits: false, comments: false, reviews: false, threads: false}
    + ($ARGS.positional | map({key: ., value: true}) | from_entries)' --args "$@")
  jq --argjson asked "$asked" 'with_entries(select($asked[.key] | not))' "$reads" > "$reads.next"
  mv "$reads.next" "$reads"
  while :; do
    variables=$(jq -c --arg owner "${repository%%/*}" --arg repo "${repository#*/}" \
      --argjson number "$number" --arg head "$head" --argjson asked "$asked" \
      '$asked + {owner: $owner, repo: $repo, number: $number, head: $head}
        + (to_entries | map({key: (.key + "After"), value: .value.cursor}) | from_entries)' \
      "$reads")
    graphql "$work/answer" PrText "$variables"
    if jq -e '.full' <<< "$asked" > /dev/null; then
      jq '.data.repository.pullRequest // {}' "$work/answer" > "$live"
    fi
    jq --slurpfile answer "$work/answer" --argjson asked "$asked" "$fold_round" "$reads" \
      > "$reads.next"
    mv "$reads.next" "$reads"
    asked=$(jq -c '. as $read
      | {full: false} + ({commits, comments, reviews, threads} | map_values(.more == true))
      | .commits = (.commits and $read.commits.total <= 1000)' "$reads")
    [ "$(jq '[.[]] | any' <<< "$asked")" = true ] || break
  done
}
read_lists full commits comments reviews threads
# READ AGAIN. GitHub's count of a list and the items it lists can disagree for a moment while an
# item lands: run 46114422660 refused #5960 at 05:58:10Z with its reviews counted 5 and listed 6,
# a review was submitted at 05:58:14Z, and a run of the same head passed at 05:59:34Z. So a list
# whose items add up to other than its total is read again, whole, from its first page, since its
# items are what the check scans, and is refused only when its third read still disagrees. The
# waits are gh-read.sh's ladder: the second read GH_RETRY_SECONDS seconds (10 by default; the
# tests set 0) after the first, the third twice as many after the second. That bound keeps a list
# GitHub never answers whole refused by name, each such list waiting at most 30 s more.
# read_again <read> <counts>: for a list whose read <read> (1, 2 or 3) found its <counts>
# (`<total> <name> but listed <listed>`) disagree: after the third, refuses it, naming both counts;
# before, says it is read again and waits for the next read.
read_again() {
  if [ "$1" -eq 3 ]; then
    { printf '%s' "GitHub's GraphQL API reports $2, so not every one can be checked" | ci_log_command error || exit "$?"; }
    exit 1
  fi
  local seconds=$(($1 * ${GH_RETRY_SECONDS:-10}))
  echo "check-pr-text: GitHub's GraphQL API reports $2, so they are read again in $seconds s"
  sleep "$seconds"
}
whole() {
  local list=$1 name=$2 broken listed total attempt=1
  while :; do
    broken=$(jq -r --arg list "$list" '.[$list].broken // empty' "$reads")
    if [ -n "$broken" ]; then
      { printf '%s' "GitHub's GraphQL API answered no page $broken of the $name, so they cannot" \
        ' all be checked' | ci_log_command error || exit "$?"; }
      exit 1
    fi
    listed=$(jq --arg list "$list" '.[$list].nodes | length' "$reads")
    total=$(jq --arg list "$list" '.[$list].total' "$reads")
    # Compared as text: an integer test inside `if` that cannot parse a number would skip the
    # refusal.
    if [ "$listed" = "$total" ]; then return 0; fi
    read_again "$attempt" "$total $name but listed $listed"
    attempt=$((attempt + 1))
    read_lists "$list"
  done
}

if ! jq -e '(.title | type == "string") and (.headRefName | type == "string")' "$live" > /dev/null 2>&1; then
  { printf '%s' "GitHub's GraphQL API answered no title and head branch for #$number" | ci_log_command error || exit "$?"; }
  exit 1
fi
jq -r '.title' "$live" | tr -d '\000' > "$text/title"
jq -r '.body // ""' "$live" | tr -d '\000' > "$text/body"
jq -r '.headRefName' "$live" | tr -d '\000' > "$text/branch"
base_ref=$(jq -r '.baseRefName // "main"' "$live")
# The receipt names the answer the text was read from; it is printed once the check has run.
updated_at=$(jq -c '.updatedAt // null' "$live")
title_status=0
if [ "$list_only" = no ] && ! grep -qE '^[a-z]+(\([^)]+\))?!?: .+' "$text/title"; then
  { printf '%s' "PR title must be a conventional commit subject (type(scope): summary). Squash merges use the PR title as the commit subject, and the release workflows version from conventional subjects — this repository's squash merges write an empty body, so the title is the only text they read." | ci_log_command error || exit "$?"; }
  title_status=1
fi
# A squash merge into main, by the merge queue or by the merge bot's PUT /pulls/{n}/merge, which
# sends no commit_title, takes the title as main's commit subject, and GitHub starts no push run of
# a commit whose message holds a skip marker: a marker in a title would skip every workflow main's
# push starts.
if [ "$list_only" = no ] && grep -qiE '\[(skip ci|ci skip|no ci|skip actions|actions skip)\]' "$text/title"; then
  { printf '%s' "PR title holds a CI skip marker ([skip ci], [ci skip], [no ci], [skip actions] or [actions skip]). A squash merge into main takes the title as the commit subject, and GitHub starts no push run of a commit that holds one, so main's own push workflows would not run for it." | ci_log_command error || exit "$?"; }
  title_status=1
fi

# git_unknown <what>: a git read the commit list needs did not come back whole.
git_unknown() {
  { printf '%s' "UNKNOWN: git could not read $1 ($(ci_log_first_line "$work/git-error")), so the pull" \
    " request's commits cannot all be checked; it is refused, not passed" | ci_log_command error || exit "$?"; }
  exit 2
}

# The commit messages, as one JSON list: THE READ's comparison, or git's list when that comparison
# is short (THE COMMITS).
commits_json="$work/commits.json"
broken=$(jq -r '.commits.broken // empty' "$reads")
if [ -n "$broken" ]; then
  { printf '%s' "GitHub's GraphQL API answered no page $broken of the commits from $(ci_log_first_line <<<"$base_ref") to $head," \
    ' so they cannot all be checked' | ci_log_command error || exit "$?"; }
  exit 1
fi
compare_read=$(jq -r 'if (.commits.nodes | length) == .commits.total then "whole"
  else "\(.commits.nodes | length) of its \(.commits.total)" end' "$reads")
if [ "$compare_read" = whole ]; then
  jq '[.commits.nodes[].message]' "$reads" > "$commits_json"
else
  # THE COMMITS. git lists every commit the comparison holds: `git log <base branch>..<head>`, the
  # range GitHub's comparison lists, oldest first. It clones the base branch's commits, read
  # anonymously from GITHUB_SERVER_URL, as the repository is public, and fetches into that clone
  # the pull request's head (refs/pull/<number>/head), then the event's head by its id when that
  # ref has moved past it. The clone and each fetch ask for no tree and no file (--filter=tree:0).
  # The reads need commits alone: `git log --no-mailmap` reads no .mailmap, which in a bare clone
  # it would take from HEAD's tree. They run with GIT_NO_LAZY_FETCH=1: the clone is partial, so a
  # read that met a missing object would fetch it by itself, the event's head with every tree of
  # its history, and the fetch by id would never run. The clone runs no automatic maintenance
  # (maintenance.auto=false): a fetch can start it in the background, where it writes into the
  # clone (a commit-graph, say) after the fetch returns, and a write that overlaps the EXIT trap's
  # removal can make the removal fail, which would replace the run's exit code. A read that fails,
  # or a list whose records do not all parse or do not add up to `git rev-list --count`, is
  # UNKNOWN: refused with exit 2, never passed.
  ci_log_guard echo "check-pr-text: GitHub's GraphQL comparison of $base_ref with $head listed $compare_read" \
    "commits, so git reads them instead"
  clone="$work/clone.git"
  if ! git clone -q --bare --filter=tree:0 --single-branch --no-tags --branch "$base_ref" \
    -c maintenance.auto=false \
    "${GITHUB_SERVER_URL:-https://github.com}/$repository" "$clone" 2> "$work/git-error"; then
    git_unknown "$(ci_log_first_line <<<"$base_ref")'s history"
  fi
  git -C "$clone" fetch -q --filter=tree:0 --no-tags origin \
    "+refs/pull/$number/head:refs/pull/$number/head" 2> "$work/git-error" || true
  if ! GIT_NO_LAZY_FETCH=1 git -C "$clone" cat-file -e "$head^{commit}" 2> /dev/null &&
    ! git -C "$clone" fetch -q --filter=tree:0 --no-tags origin "$head" 2> "$work/git-error"; then
    git_unknown "#$number's head $head"
  fi
  range="refs/heads/$base_ref..$head"
  if ! GIT_NO_LAZY_FETCH=1 git -C "$clone" log -z --reverse --date-order --no-show-signature \
    --no-mailmap --format='%H%n%B' "$range" > "$work/git-commits" 2> "$work/git-error" ||
    ! listed_commits=$(GIT_NO_LAZY_FETCH=1 git -C "$clone" rev-list --count "$range" 2> "$work/git-error"); then
    git_unknown "the commits from $(ci_log_first_line <<<"$base_ref") to $head"
  fi
  # Each record: the sha, then the message, which git ends with a newline that GitHub's message
  # does not carry.
  if ! jq -R -s 'def chomp: if endswith("\n") then .[:-1] | chomp else . end;
      split("\u0000")[:-1]
      | map(capture("\\A(?:[0-9a-f]{40}|[0-9a-f]{64})\n(?<message>[\\s\\S]*)\\z") | .message | chomp)' \
    "$work/git-commits" > "$commits_json" 2> "$work/git-error"; then
    git_unknown "the commits from $(ci_log_first_line <<<"$base_ref") to $head as records"
  fi
  parsed_commits=$(jq length "$commits_json")
  if [ "$parsed_commits" != "$listed_commits" ]; then
    echo "git lists $listed_commits commits and $parsed_commits of its records parse" > "$work/git-error"
    git_unknown "the commits from $(ci_log_first_line <<<"$base_ref") to $head whole"
  fi
  if [ "$listed_commits" -gt 1000 ]; then
    ci_log_guard echo "check-pr-text: git lists $listed_commits commits from $base_ref to $head, past the 1000 that" \
      "GitHub's comparison lists; every one is read" >&2
  fi
fi
jq -r '.[]' "$commits_json" | tr -d '\000' > "$text/commits"

# Who counts: an issue comment, review or review comment is scanned only when an App installed on
# this repository posted it (it posts as a Bot, which only such an App or github-actions can do;
# Legion's role Apps carry the CONTRIBUTOR association here, so association alone would drop them)
# or its author is the repository's owner, a member of its organization or a collaborator. On a
# public repository anyone signed in can comment or review, and every run reports the required
# check; a stranger's text skipped this way can neither fail the check nor clear one that failed.
# Each skipped item is printed as `skipped <kind>:<id>: its author (<association>) is not
# trusted`, with no text and no login: a stranger chooses the login, and a login can spell a
# private name, which nothing here would mask.
trusted='(.author.__typename // "") == "Bot" or (.authorAssociation // "" | IN("OWNER", "MEMBER", "COLLABORATOR"))'

# write_items <kind> <nodes>: writes the body of every trusted item of <nodes>, a JSON list of
# THE READ's nodes, to $text/<kind>:<id>, the id GitHub gives it (fullDatabaseId, the REST id), and
# adds that name to item_files. An item whose id is not a whole number is refused rather than
# scanned in part.
write_items() {
  local kind=$1 nodes=$2 id trust association body
  jq -r ".[] | [(.fullDatabaseId // \"\" | tostring), ($trusted | tostring),
      \"\(.authorAssociation // \"<none>\")\",
      (.body // \"\" | explode | map(select(. != 0)) | implode | @base64)] | @tsv" \
    "$nodes" > "$work/items"
  while IFS=$'\t' read -r id trust association body; do
    if ! [[ $id =~ ^[0-9]+$ ]]; then
      { printf '%s' "GitHub's GraphQL API lists a $kind of #$number whose id is not a whole number," \
        ' so it cannot be reported' | ci_log_command error || exit "$?"; }
      exit 1
    fi
    if [ "$trust" = true ]; then
      base64 -d <<< "$body" > "$text/$kind:$id"
      item_files+=("$kind:$id")
    else
      ci_log_guard echo "skipped $kind:$id: its author ($association) is not trusted"
    fi
  done < "$work/items"
}
whole comments "issue comments of #$number"
whole reviews "reviews of #$number"
whole threads "review threads of #$number"
jq '.comments.nodes' "$reads" > "$work/comment-nodes"
jq '.reviews.nodes' "$reads" > "$work/review-nodes"
# Each review thread's comments: the first 100 came with its page of threads, and the rest are
# read 100 at a time by the thread's id. They are listed in the order of their ids, as GitHub's
# REST list of a pull request's review comments gives them.
if ! jq -e "$page_defs"' all(.threads.nodes[]; (.comments | is_page) and (.id | type) == "string" and .id != "")' \
  "$reads" > /dev/null; then
  { printf '%s' "GitHub's GraphQL API answered a review thread of #$number with no page of its" \
    ' comments, so they cannot all be checked' | ci_log_command error || exit "$?"; }
  exit 1
fi
long_defs='def long: .pageInfo.hasNextPage or (.nodes | length) != .totalCount;'
jq -c "$long_defs"' .threads.nodes[].comments | select(long | not) | .nodes[]' "$reads" \
  > "$work/review-comment-nodes"
# is_page holds a cursor to a string only while more follow, so @tsv can refuse a last page's
# cursor, and jq's error quotes it: that error goes to the log inside a block.
ci_log_guard_stderr jq -r "$long_defs"' .threads.nodes | to_entries[] | .key as $i | .value.id as $id | .value.comments
  | select(long)
  | [$i + 1, $id, (.nodes | length), .totalCount, .pageInfo.hasNextPage, (.pageInfo.endCursor // "")]
  | @tsv' "$reads" > "$work/long-threads"
# The rows come on fd 3, so no command inside the loop can take them as its stdin.
while IFS=$'\t' read -r -u 3 thread thread_id listed total more cursor; do
  jq -c --argjson thread "$thread" '.threads.nodes[$thread - 1].comments.nodes[]' "$reads" \
    > "$work/thread-nodes"
  attempt=1
  while :; do
    while [ "$more" = true ]; do
      # An empty cursor, a read again's, asks for the thread's first page.
      variables=$(jq -nc --arg thread "$thread_id" --arg after "$cursor" \
        '{thread: $thread, after: (if $after == "" then null else $after end)}')
      graphql "$work/answer" ThreadComments "$variables"
      if ! jq -e "$page_defs"' .data.node.comments | is_page' "$work/answer" > /dev/null; then
        { printf '%s' "GitHub's GraphQL API answered no page of the comments of review thread" \
          " $thread of #$number past its first $listed, so they cannot all be checked" | ci_log_command error || exit "$?"; }
        exit 1
      fi
      jq -c '.data.node.comments.nodes[]' "$work/answer" >> "$work/thread-nodes"
      IFS=$'\t' read -r listed total more cursor < <(ci_log_guard_stderr jq -r --argjson listed "$listed" \
        '.data.node.comments | [$listed + (.nodes | length), .totalCount, .pageInfo.hasNextPage,
          (.pageInfo.endCursor // "")] | @tsv' "$work/answer")
    done
    if [ "$listed" = "$total" ]; then break; fi
    read_again "$attempt" "$total comments in review thread $thread of #$number but listed $listed"
    attempt=$((attempt + 1))
    : > "$work/thread-nodes"
    listed=0 more=true cursor=''
  done
  cat "$work/thread-nodes" >> "$work/review-comment-nodes"
done 3< "$work/long-threads"
jq -s 'sort_by(.fullDatabaseId // "" | tostring | [length, .])' "$work/review-comment-nodes" \
  > "$work/review-comment-nodes.json"
lists=(
  comment "$work/comment-nodes"
  review "$work/review-nodes"
  review-comment "$work/review-comment-nodes.json"
)
kinds=()
item_files=()
for ((i = 0; i < ${#lists[@]}; i += 2)); do
  kinds+=("${lists[i]}")
  write_items "${lists[i]}" "${lists[i + 1]}"
done

# check-private-names.sh runs from $text, its root, over the names below it, so each line it prints
# names an item by its file's name, <kind>:<id>. It records each finding's name: in a step its
# annotations go to the step's sink, which its report below does not hold, so the guidance below
# is decided from its exit and that record.
kind_pattern="($(IFS='|'; echo "${kinds[*]}"))"
: > "$work/findings"
status=0
(cd "$text" && PRIVATE_NAME_BARE_HOSTS=yes PRIVATE_NAME_RULES=$name_rules PRIVATE_NAME_SCAN_ROOT=$text \
  PRIVATE_NAME_FINDINGS="$work/findings" "$script_dir/check-private-names.sh" title body branch commits "${item_files[@]}") \
  > "$work/report" 2>&1 || status=$?
# no_receipt <why>: the run has no verdict. The status is set before anything is written, so a
# write that returns a failure too still leaves exit 2.
no_receipt() {
  status=2
  printf '%s' "check-pr-text: $1, so this run has no verdict and prints no receipt" | ci_log_command error || true
}
# On stderr, the stream of this script's guard blocks: with no token file the report holds the
# check's annotations, which the runner can drop on stdout beside a block (ci-log-guard.sh).
if ! cat "$work/report" >&2; then no_receipt "the check's report could not be printed"; fi
# THE RECEIPT, from what ran. Only a check that reached its verdict applied its rules: it exits 0
# or 1 and prints its closing line, the count of findings or the line that names none. Any other
# end (a refusal with exit 2, a signal, a script that did not start, a stop partway) applied no
# rule as a whole and prints no receipt. A run with the list that the check says read no term (it
# warns and keeps the other rules' exit where the event allows it) applied rules 1 to 3 and the
# title rule alone. Each read of the report tells "absent" (grep's 1) from a failed read (its 2 or
# more). What this script guarantees on its own failures is the receipt, not the exact code: a
# report it cannot read or print, or a receipt it cannot build or write, prints no receipt, and the
# run exits 2 (or, where a write ends the shell by a signal, that signal's status).
# report_has <pattern>: 0 when the report holds a line matching it, 1 when not, 2 when the read failed.
report_has() {
  local found=0
  grep -qE "$1" "$work/report" || found=$?
  if [ "$found" -gt 1 ]; then found=2; fi
  return "$found"
}
if [ "$status" -eq 0 ] || [ "$status" -eq 1 ]; then
  verdict=0
  report_has '^check-private-names: ([0-9]+ finding\(s\) |no file or path names )' || verdict=$?
  if [ "$verdict" -eq 2 ]; then
    no_receipt "the check's report could not be read"
  elif [ "$verdict" -eq 0 ]; then
    read_terms=0
    report_has '^check-private-names: PRIVATE_NAME_TERMS: [0-9]+ terms? read$' || read_terms=$?
    if [ "$read_terms" -eq 2 ]; then
      no_receipt "the check's report could not be read"
    else
      if [ "$mode" = with-list ] && [ "$read_terms" -eq 1 ]; then
        mode=no-list rules='["title","1","2","3"]'
      fi
      if receipt=$(jq -cn --arg mode "$mode" --argjson rules "$rules" --argjson number "$number" \
        --arg head "$head" --argjson updated_at "$updated_at" \
        '{mode: $mode, rules: $rules, pull_request: $number, head_sha: $head, updated_at: $updated_at}') &&
        [ -n "$receipt" ]; then
        if ! printf 'PR_TEXT_RECEIPT %s\n' "$receipt"; then
          no_receipt "the receipt could not be printed"
        fi
      else
        no_receipt "the receipt could not be written"
      fi
    fi
  fi
fi
# The footer is advice: a write of it that fails changes no exit (|| true keeps set -e from
# replacing the status with the write's).
if [ "$status" -ne 0 ] && grep -q -z -x -E "$kind_pattern:[0-9]+" "$work/findings"; then
  {
    echo "  - a comment, review or review comment reported above is public on the pull request's page"
    echo "    now: delete each comment and review comment, since an edit keeps the old text in its"
    echo "    edit history, which anyone who can read the repository can open; a submitted review"
    echo "    cannot be deleted, so edit its body and delete the old revision from that history."
    echo "    Then re-run the newest failed run of each check that reported it on the current head:"
    echo "    ci.yaml's pr-title job, which posts the push's pr-title; pr-title.yaml's run once for"
    echo "    each other event that is red; and private-names.yaml's run, which posts private-names"
    echo "    with the deployment's list, where that check is red (\`gh run rerun <run-id> --failed\`)."
    echo "    Never re-run an older run: it checks the commits of the head its own event named, and"
    echo "    its check lands on that head, not the current one."
  } >&2 || true
fi

if [ "$status" -eq 0 ] && [ "$title_status" -ne 0 ]; then
  exit 1
fi
exit "$status"
