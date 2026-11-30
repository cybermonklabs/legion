#!/usr/bin/env bash
# Runs check-private-names.sh over a pull request's title, body, branch name and commits (each
# commit's message, author name and email, and committer name and email), and over every issue
# comment, review and review comment on it that a trusted author posted (see "Who counts" below).
# The first four are as public as the tree: with this
# repository's squash settings (the pull request title, then a blank message), the title becomes
# main's commit subject; the release workflows' generated notes list merged titles; the branch
# name keeps showing on the pull request's page after the branch is deleted; and each commit's
# message, author and committer stay public on the pull request's page. A comment, review or review
# comment is public on the pull request's page from the moment it is posted. A hit is reported as
# `title:<line>`, `body:<line>`, `branch:<line>`, `commits:<line>`, `comment:<id>:<line>`,
# `review:<id>:<line>` or `review-comment:<id>:<line>` (the id GitHub gives that issue comment,
# review or review comment), never its text. That run reads the third rule's form for a pull
# request's own text too (PRIVATE_NAME_BARE_HOSTS=yes): a host that ends in `.internal`, which a
# run over the tree passes (check-private-names.sh's header says why).
#
# Then it holds the pull request's new text to check-private-names.sh's rule 6 (an issue key of the
# deployment's own projects), from a cutoff it derives at each run: the section "THE ISSUE-KEY
# RULE" below says how, and which text. No rule refuses a Dispatch link for being one; a name,
# term or issue key in it is still refused. A hit there is reported as
# `title:<line>`, `body:<line>`, `<kind>:<id>:<line>`, `commit:<sha>:<line>` for a
# commit's message, `commit:<sha>:<path>:<line>` for a line a commit adds, or
# `files:<path>:<line>` for a line of the pull request's net diff, which is read in place of a
# merge commit's own diff, each path masked where it holds a name.
#
# It also requires the title to be a conventional commit subject (`type(scope): summary`, the
# scope and a `!` optional): squash merges use the title as main's commit subject, and the release
# workflows version from conventional subjects; this repository's squash merges write an empty
# body, so the title is the only text they read. That failure prints no title text
# either.
#
# It reads the event payload GitHub writes to GITHUB_EVENT_PATH, never the step's environment,
# which the runner prints in the job log. A pull_request payload carries
# the pull request: its number, and the base and head sha the run checks, which is the head the
# event names rather than whatever head the pull request has by the time GitHub is read, since a
# push can land while the job runs and gets a run of its own. A payload without one is refused.
# The rest it reads with gh (GH_TOKEN, GITHUB_REPOSITORY) through GitHub's GraphQL API, whose
# budget is its own, apart from the REST budget the rest of CI spends (THE READ below says what it
# asks for and how it reads every page), each call retry_fetch's ladder run through gh-read.sh's
# gh_wait_reset, which waits out a spent API budget (REST's or GraphQL's) only when the wait and
# one more ladder fit within the JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES both steps that run
# this script set, and fails by name otherwise. The title, body and branch name are the pull
# request's as it has them now, not the payload's: `.github/workflows/ci.yaml#pr-title` job
# checks at a push and can finish long after a later edit's pr-title.yaml run, and both carry
# pr-title on the head, so a check of the push's own text would report a pass over the edit's
# refusal. The commits are those from the base branch to the event's head, and the issue
# comments, reviews and review comments every one the pull request holds. GitHub reports a total
# for each list, and its count and its items can disagree for a moment while an item lands, or
# when the list changes between two pages of one read: such a list (the commits aside: THE READ
# below) is read again, whole, up to twice (READ AGAIN below), and one whose last read still
# disagrees is refused loudly here, naming the list, instead of silently scanning part of it; the
# next push or edit run and `.github/workflows/ci.yaml#pr-title` job's next run (ci.yaml says when
# it runs) read it again, and those runs' checks are the ones the merge reads. A NUL byte in any
# of them, which would make `grep -I` treat the file as binary and skip it, is stripped first.
#
# Usage: GITHUB_EVENT_PATH=<payload> GITHUB_REPOSITORY=<owner>/<repo> .github/scripts/check-pr-text.sh
# CI runs it in `.github/workflows/ci.yaml#pr-title` job at every push to a pull request that is not a draft, when
# a draft is marked ready, and on the merge queue's group, where that job finds the queued pull
# request with find-pr-payload.sh; that job's own check run carries the verdict as pr-title on
# each. It runs in pr-title.yaml when a pull request is edited, the event ci.yaml does not run on
# (.github/ci-notes/ci.md#why-the-router-runs-on-these-events-and-no-others says why it runs on no
# other); its tests are in check-private-names.test.sh, those of the term list in
# check-private-names-terms.test.sh, and those of the issue-key rule in
# check-private-names-keys.test.sh.
# check-private-names.sh takes PRIVATE_NAME_TERMS, the deployment's own list, and
# GITHUB_EVENT_NAME from this script's environment, so both of those steps map that secret: on
# the merge queue's group the list is required (check-private-names.sh's header), and this script
# then exits 2 without it.
set -euo pipefail

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the pull request event payload}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
script_dir=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
text=$(mktemp -d)
work=$(mktemp -d)
trap 'rm -rf "$text" "$work"' EXIT

pull="$work/pull.json"
if ! jq -e '.pull_request' "$event" > "$pull"; then
  echo "::error::the event payload carries no pull request" >&2
  exit 1
fi
number=$(jq -er '.number' "$pull")
base=$(jq -er '.base.sha' "$pull")
head=$(jq -er '.head.sha' "$pull")
cutoff_file=.github/issue-key-cutoff

# THE READ. One GraphQL query, PrText, asks for the pull request's title, body, branch names,
# creation time and diff totals; the commits of GitHub's comparison of its base branch with the
# event's head; the commits on the base branch that touch the issue-key rule's marker (THE
# ISSUE-KEY RULE below); and its issue comments, reviews and review threads, each thread with its
# review comments. Every list comes as a page of 100 with its total, but a thread's comments come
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
# 2026-11-22: 1000 listed of its 1872). So a comparison listed short of its total is read from the
# REST compare route instead, from the payload's base sha to the event's head, and refused if that
# comes back short too; one whose total is above 1000 is read no further than its first page,
# since its later pages cannot make it whole. A comparison GitHub cannot make is an error in its
# answer, which gh fails on, so it is refused as the read is. Each commit's date is GitHub's
# committedDate, which is in UTC as the REST route's is: its committer { date } keeps the
# committer's own offset, and THE ISSUE-KEY RULE compares the date as text with a cutoff in UTC.
read -r -d '' pr_query << 'GRAPHQL' || true
query PrText($owner: String!, $repo: String!, $number: Int!, $head: String!, $marker: String!,
  $full: Boolean!, $commits: Boolean!, $commitsAfter: String, $history: Boolean!,
  $historyAfter: String, $comments: Boolean!, $commentsAfter: String, $reviews: Boolean!,
  $reviewsAfter: String, $threads: Boolean!, $threadsAfter: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      title @include(if: $full)
      body @include(if: $full)
      headRefName @include(if: $full)
      baseRefName @include(if: $full)
      createdAt @include(if: $full)
      changedFiles @include(if: $full)
      additions @include(if: $full)
      deletions @include(if: $full)
      baseRef {
        compare(headRef: $head) @include(if: $commits) {
          commits(first: 100, after: $commitsAfter) {
            totalCount
            pageInfo { hasNextPage endCursor }
            nodes {
              oid
              message
              author { name email }
              committedDate
              committer { name email }
              parents { totalCount }
            }
          }
        }
        target @include(if: $history) {
          ... on Commit {
            history(first: 100, after: $historyAfter, path: $marker) {
              totalCount
              pageInfo { hasNextPage endCursor }
              nodes { oid }
            }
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
# Every read of the API below retries: .github/scripts/ci-retry.sh makes five bounded attempts,
# the last starting 150 s after the first, so a refusal costs this lane a wait rather than the
# required pr-title check (dispatch://INFRA-1545, R1). Each read's redirection is this shell's
# own and is applied once: the helper buffers every attempt's output and prints the successful
# attempt's alone, so no refused attempt's body reaches the file. gh_wait_reset, in front of
# each, runs that ladder once more after a rate limit's wait, and only when the two fit. The
# ladder asks again after an attempt that exits non-zero and after nothing else: gh fails on a
# GraphQL answer that carries an error, HTTP 200 or not, so that answer is asked for again, and
# an answer gh exits 0 on is the script's to read, as it was before the ladder.
#
# 30 s per attempt, for each: the bound .github/ci-budgets.md's Retries note gives a `gh api`
# read, ten times the about 3 s one takes. Each round of THE READ is one `gh api graphql` call,
# and so is each page of a review thread's later comments.
# shellcheck source=.github/scripts/ci-retry.sh
. "$script_dir/ci-retry.sh"
# last_attempt <directory>: the highest <n> among the stderr.<n> and status.<n> retry_fetch kept in
# that directory, named in CI_RETRY_ATTEMPT_DIR (ci-retry.sh's header), which is the last attempt
# the ladder made; 0 where it holds none, a ladder retry_fetch refused before its first attempt.
# Its scan mirrors retry_fetch's own numbering in .github/scripts/ci-retry.sh (the names
# stderr.<n> and status.<n>, a suffix with a leading zero or a non-digit skipped), so a change of
# that rule changes each copy, this one and those in cancel-started-act.sh (attempt_words),
# dispatch-browser-fetch-binaries.sh and dispatch-browser-run-reads.sh; ci-retry.sh may define no
# second function (its header, which ci-retry.test.sh holds it to), which is why each script
# carries its own copy.
last_attempt() {
  local entry n=0
  for entry in "$1"/stderr.* "$1"/status.*; do
    entry=${entry##*.}
    case $entry in '' | 0* | *[!0-9]*) continue ;; esac
    [ "$entry" -le "$n" ] || n=$entry
  done
  echo "$n"
}
# graphql <answer> <operation> <variables>: asks GitHub's GraphQL API that operation with those
# variables (a JSON object) and writes the answer to <answer>, retry_fetch's ladder run through
# gh_wait_reset. The request is a file, so every attempt, and the ladder gh_wait_reset runs again
# after a wait for a spent GraphQL budget, sends it whole: an attempt after the first would find
# stdin already read. gh's standard error reaches the log, in order, when gh_wait_reset's run of
# the ladder ends (gh-read.sh's stated limit), inside each attempt's block, where gh_wait_reset
# reads a rate limit's refusal in it, and retry_fetch keeps each attempt's words apart in the
# directory this call names in CI_RETRY_ATTEMPT_DIR, a directory for each call, so the refusal
# reads the words of the attempt with the highest number there, the last one the ladder made
# (after a wait, the second ladder's last: both number into the one directory).
# Until dispatch://INFRA-2037 each attempt was a wrapper that copied gh's words aside, because the
# helper kept none, and --stderr is no way round that: it would send every attempt's lines,
# retry_fetch's own among them, to one file rather than to the log. An answer that carries any
# other error, which gh reports by failing, on each of the ladder's attempts, or a budget the
# helper could not wait for (its own ::error:: line names why), is refused by name, with the first
# line of those words, and with none where the ladder made no attempt.
graphql() {
  local answer=$1 operation=$2 variables=$3 query=$pr_query attempt_dir last
  [ "$operation" = PrText ] || query=$thread_query
  jq -n --arg query "$query" --arg operation "$operation" --argjson variables "$variables" \
    '{query: $query, operationName: $operation, variables: $variables}' > "$work/request.json"
  attempt_dir=$(mktemp -d "$work/graphql.XXXXXX")
  if ! CI_RETRY_ATTEMPT_DIR="$attempt_dir" gh_wait_reset retry_fetch "the $operation read of #$number" 30 -- \
    gh api graphql --input "$work/request.json" > "$answer"; then
    last=$(last_attempt "$attempt_dir")
    echo "::error::GitHub's GraphQL API did not answer the $operation read of #$number" \
      "($([ "$last" -eq 0 ] || head -n 1 "$attempt_dir/stderr.$last")), so its text cannot be checked" >&2
    exit 1
  fi
}
# is_page: whether a list's answer is a page of it: its nodes, a whole-number total, and whether
# more follow, with the cursor they follow from when they do.
page_defs='def is_page: type == "object" and (.nodes | type) == "array"
  and (.totalCount | type) == "number" and (.totalCount | floor) == .totalCount
  and (.pageInfo.hasNextPage | type) == "boolean"
  and (.pageInfo.hasNextPage == false or (.pageInfo.endCursor | type) == "string");'
# The read so far, $reads: for each list, its nodes, its total, whether more follow and the cursor
# they follow from, or the page whose answer was no page of it (`broken`), after which it is asked
# for no more. A round's answer is folded into it for each list the round asked for ($asked).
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
| fold("history"; $pr.baseRef.target.history)
| fold("comments"; $pr.comments)
| fold("reviews"; $pr.reviews)
| fold("threads"; $pr.reviewThreads)'
live="$work/live.json"
reads="$work/reads.json"
echo '{}' > "$reads"
# read_lists <list>...: reads the named lists (full, PrText's flag for the pull request's own
# fields, among them) in rounds of PrText, folding each answer into $reads, each list from its first
# page: what $reads held of it is dropped first. While a page says more follow, the next round asks
# again for those lists alone, each from its own cursor. The answer of the round that asks for full,
# which only the run's first call does, is the pull request as it is now ($live).
read_lists() {
  local asked variables
  asked=$(jq -nc '{full: false, commits: false, history: false, comments: false, reviews: false,
    threads: false} + ($ARGS.positional | map({key: ., value: true}) | from_entries)' --args "$@")
  jq --argjson asked "$asked" 'with_entries(select($asked[.key] | not))' "$reads" > "$reads.next"
  mv "$reads.next" "$reads"
  while :; do
    variables=$(jq -c --arg owner "${repository%%/*}" --arg repo "${repository#*/}" \
      --argjson number "$number" --arg head "$head" --arg marker "$cutoff_file" \
      --argjson asked "$asked" \
      '$asked + {owner: $owner, repo: $repo, number: $number, head: $head, marker: $marker}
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
      | {full: false} + ({commits, history, comments, reviews, threads} | map_values(.more == true))
      | .commits = (.commits and $read.commits.total <= 1000)' "$reads")
    [ "$(jq '[.[]] | any' <<< "$asked")" = true ] || break
  done
}
read_lists full commits history comments reviews threads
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
    echo "::error::GitHub's GraphQL API reports $2, so not every one can be checked" >&2
    exit 1
  fi
  local seconds=$(($1 * ${GH_RETRY_SECONDS:-10}))
  echo "check-pr-text: GitHub's GraphQL API reports $2, so they are read again in $seconds s"
  sleep "$seconds"
}
# whole <list> <name>: refuses, naming <name>, a list GitHub answered no page of, and reads again
# one whose pages add up to other than its total (READ AGAIN), refusing it when they still do.
whole() {
  local list=$1 name=$2 broken listed total attempt=1
  while :; do
    broken=$(jq -r --arg list "$list" '.[$list].broken // empty' "$reads")
    if [ -n "$broken" ]; then
      echo "::error::GitHub's GraphQL API answered no page $broken of the $name, so they cannot" \
        "all be checked" >&2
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
  echo "::error::GitHub's GraphQL API answered no title and head branch for #$number" >&2
  exit 1
fi
jq -r '.title' "$live" | tr -d '\000' > "$text/title"
jq -r '.body // ""' "$live" | tr -d '\000' > "$text/body"
jq -r '.headRefName' "$live" | tr -d '\000' > "$text/branch"
base_ref=$(jq -r '.baseRefName // "main"' "$live")
title_status=0
if ! grep -qE '^[a-z]+(\([^)]+\))?!?: .+' "$text/title"; then
  echo "::error::PR title must be a conventional commit subject (type(scope): summary). Squash merges use the PR title as the commit subject, and the release workflows version from conventional subjects — this repository's squash merges write an empty body, so the title is the only text they read." >&2
  title_status=1
fi

# The commits, as one list of {sha, message, author, committer (with the date in UTC), parents
# (their count)}: THE READ's comparison, or the compare route's when that comparison is short.
commits_json="$work/commits.json"
broken=$(jq -r '.commits.broken // empty' "$reads")
if [ -n "$broken" ]; then
  echo "::error::GitHub's GraphQL API answered no page $broken of the commits from $base_ref to $head," \
    "so they cannot all be checked" >&2
  exit 1
fi
compare_read=$(jq -r 'if (.commits.nodes | length) == .commits.total then "whole"
  else "\(.commits.nodes | length) of its \(.commits.total)" end' "$reads")
if [ "$compare_read" = whole ]; then
  jq '[.commits.nodes[] | {sha: .oid, message, author: (.author // {} | {name, email}),
      committer: ((.committer // {} | {name, email}) + {date: .committedDate}),
      parents: (.parents.totalCount // 0)}]' \
    "$reads" > "$commits_json"
else
  echo "check-pr-text: GitHub's GraphQL comparison of $base_ref with $head listed $compare_read" \
    "commits, so the compare route reads them instead"
  # GitHub limits this route to 250 commits for a call with no paging parameter: `?per_page=100`
  # is that parameter, and asks for the largest page GitHub serves; `--paginate` then reads every
  # page it creates, printing one JSON object per page, each repeating total_commits.
  compare_json="$work/compare.json"
  gh_wait_reset retry_fetch "the pull request's commits" 30 -- \
    gh api "repos/$repository/compare/$base...$head?per_page=100" --paginate > "$compare_json"
  total_commits=$(jq -s '.[0].total_commits // empty' "$compare_json")
  if ! [[ $total_commits =~ ^[0-9]+$ ]]; then
    echo "::error::the compare route's answer for $base...$head names no whole-number" \
      "total_commits, so the commit list cannot be checked against it" >&2
    exit 1
  fi
  listed_commits=$(jq -s '[.[].commits[]] | length' "$compare_json")
  if [ "$listed_commits" -ne "$total_commits" ]; then
    echo "::error::the compare route reports $total_commits commits from the pull request's base to" \
      "$head but listed $listed_commits, so not every commit can be checked" >&2
    exit 1
  fi
  jq -s '[.[].commits[] | {sha, message: .commit.message, author: (.commit.author | {name, email}),
      committer: (.commit.committer | {name, email, date}), parents: (.parents // [] | length)}]' \
    "$compare_json" > "$commits_json"
fi
jq -r '.[] | .message, .author.name, .author.email, .committer.name, .committer.email' "$commits_json" |
  tr -d '\000' > "$text/commits"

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
# THE READ's nodes, to $text/<kind>/<id>, the id GitHub gives it (fullDatabaseId, the REST id). An
# item whose id is not a whole number is refused rather than scanned in part.
write_items() {
  local kind=$1 nodes=$2 id trust association body
  mkdir "$text/$kind"
  jq -r ".[] | [(.fullDatabaseId // \"\" | tostring), ($trusted | tostring),
      \"\(.authorAssociation // \"<none>\")\",
      (.body // \"\" | explode | map(select(. != 0)) | implode | @base64)] | @tsv" \
    "$nodes" > "$work/items"
  while IFS=$'\t' read -r id trust association body; do
    if ! [[ $id =~ ^[0-9]+$ ]]; then
      echo "::error::GitHub's GraphQL API lists a $kind of #$number whose id is not a whole number," \
        "so it cannot be reported" >&2
      exit 1
    fi
    if [ "$trust" = true ]; then
      base64 -d <<< "$body" > "$text/$kind/$id"
    else
      echo "skipped $kind:$id: its author ($association) is not trusted"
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
  echo "::error::GitHub's GraphQL API answered a review thread of #$number with no page of its" \
    "comments, so they cannot all be checked" >&2
  exit 1
fi
# A thread is long when its first page of comments says more follow or adds up to other than
# their total: its comments are read on by its id, and read again from their first page while
# they still add up to other than their total (READ AGAIN). A thread's comments reach
# review-comment-nodes once its read is whole, so a read again leaves none of an earlier read's.
long_defs='def long: .pageInfo.hasNextPage or (.nodes | length) != .totalCount;'
jq -c "$long_defs"' .threads.nodes[].comments | select(long | not) | .nodes[]' "$reads" \
  > "$work/review-comment-nodes"
jq -r "$long_defs"' .threads.nodes | to_entries[] | .key as $i | .value.id as $id | .value.comments
  | select(long)
  | [$i + 1, $id, (.nodes | length), .totalCount, .pageInfo.hasNextPage, (.pageInfo.endCursor // "")]
  | @tsv' "$reads" > "$work/long-threads"
# The rows come on fd 3, so no command inside the loop can take them as its stdin.
while IFS=$'\t' read -r -u 3 thread thread_id listed total more cursor; do
  # The thread's comments of the read under way, from its first page that THE READ answered.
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
        echo "::error::GitHub's GraphQL API answered no page of the comments of review thread" \
          "$thread of #$number past its first $listed, so they cannot all be checked" >&2
        exit 1
      fi
      jq -c '.data.node.comments.nodes[]' "$work/answer" >> "$work/thread-nodes"
      IFS=$'\t' read -r listed total more cursor < <(jq -r --argjson listed "$listed" \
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
# Each kind a hit is reported under, beside its nodes; the scan and the report below take the
# kinds from here.
lists=(
  comment "$work/comment-nodes"
  review "$work/review-nodes"
  review-comment "$work/review-comment-nodes.json"
)
kinds=()
for ((i = 0; i < ${#lists[@]}; i += 2)); do
  kinds+=("${lists[i]}")
  write_items "${lists[i]}" "${lists[i + 1]}"
done

# The guard scans these by their absolute names; the log names each by the part after the
# temporary directory, and an item as <kind>:<id>.
kind_pattern="($(IFS='|'; echo "${kinds[*]}"))"
status=0
PRIVATE_NAME_BARE_HOSTS=yes "$script_dir/check-private-names.sh" "$text/title" "$text/body" "$text/branch" "$text/commits" \
  "${kinds[@]/#/$text/}" 2>&1 | sed -E -e "s|$text/||g" -e "s#(^|[:=])$kind_pattern/([0-9]+)#\\1\\2:\\3#g" \
  > "$work/report" || status=$?
cat "$work/report" >&2
if [ "$status" -ne 0 ] && grep -q -E "(^|[:=])$kind_pattern:[0-9]+:" "$work/report"; then
  echo "  - a comment, review or review comment reported above is public on the pull request's page"
  echo "    now: delete each comment and review comment, since an edit keeps the old text in its"
  echo "    edit history, which anyone who can read the repository can open; a submitted review"
  echo "    cannot be deleted, so edit its body and delete the old revision from that history."
  echo "    Then re-run the newest failed run of each check that reported it on the current head:"
  echo "    lint, which also posts the push's pr-title, and pr-title.yaml's run once for each other"
  echo "    event that is red (\`gh run rerun <run-id> --failed\`)."
  echo "    Never re-run an older run: it checks the commits of the head its own event named, and"
  echo "    its check lands on that head, not the current one."
fi
# THE ISSUE-KEY RULE (check-private-names.sh's rule 6: an issue key of the deployment's own
# projects), over new text only. Its cutoff is derived, never typed: the commit that added
# .github/issue-key-cutoff to the base branch is the one that told every worker to keep keys out
# of this repository's text (skills/legion-worker/references/pr-body.md), and the cutoff is the
# publish time of the earliest legion-v* release whose commit
# contains it, found at a cost that does not grow with the releases (below). No such commit, or no
# such release yet, and the rule is inactive; a history or a release GitHub does not answer is
# UNKNOWN, and refused. Once active, a
# pull request opened before the cutoff is not read for it; one opened after it is read in its
# title and body, every trusted comment, review and review comment (all posted after it), and
# each commit whose committer date is at or after the cutoff: its message, and the lines and paths
# it adds. A merge commit's own diff is against its first parent, which for a merge of the base
# branch forward is everything the base branch changed since the branch left it, other pull
# requests' text among it: so a merge's message is read, its own diff is not, and the pull
# request's net diff (the pulls files route, the lines the pull request adds to its base) is read
# once instead, which holds any line typed while resolving a conflict. The net diff is the whole
# pull request's, so it also holds the lines of its commits dated before the cutoff: a pull request
# opened after the cutoff that holds a forward merge is read whole, those older lines included.
# That exception errs toward reading more, and each of those lines lands on main as new text
# anyway. A key that the new commits also remove is carried over, not new: a line edited around a
# key it already held (whatever punctuation now follows it), a file moved with its keys, or a line
# one commit removes and a later one puts back, passes (THE DIFF READING below). A diff
# GitHub's REST answer does not hold whole (a file that adds lines with no patch, which GitHub
# leaves out for a large file, or a list short of the diff's totals) is read from git instead, and
# only a diff neither holds whole is UNKNOWN, and refused. The branch name is not read by this
# rule, neither on its own nor where a merge commit's message names the pull request's branch or
# its base branch, as a forward merge's does; any other message is read as written. The daemon
# names an issue's branch after its key today, and the change that names branches another way adds
# the branch to this rule.
key_status=0
# The commits on the base branch that touch the marker come with THE READ. The rule's other three
# reads of the API, one release, one commit's files and the pull request's files, retry as THE
# READ does, each at 30 s an attempt: measured 2026-11-19 from a Legion pod, one release answered
# in 0.9 s, #4348's commit with its 73 files in 1.1 s and the files of a pull request of 119 files
# and 1,090,069 bytes, two pages, in 1.7 s, so the largest of them takes under a sixth of its bound.
whole history "commits on $base_ref that touch $cutoff_file"
skill_commit=$(jq -r '.history.nodes | last | .oid // empty' "$reads")
cutoff=''
if [ -z "$skill_commit" ]; then
  echo "check-pr-text: the issue-key rule is inactive: no commit on $base_ref adds $cutoff_file"
else
  # The earliest release that contains the marker commit is the lowest legion-v version that
  # contains it and has a published release: release.yaml computes each legion version from the
  # highest existing tag (release-push.sh version) and runs one release at a time (its concurrency
  # group, never cancelled), so a higher version is tagged and published after every lower one.
  # That order is checked, not trusted: the next version's release, when it has one, must be
  # published no earlier, or the cutoff is refused as UNKNOWN. Which tags contain the marker is
  # git's answer, from a clone of the base branch's commits alone (--filter=tree:0: no tree, no
  # file), read anonymously, as the repository is public; the legion-v tags are lightweight tags on
  # those commits, so their refs come from one ref listing. A tag whose commit the clone lacks is
  # fetched by update-ref itself, that one commit from the partial clone's own remote, and the tags
  # are fetched only when that fails. So each run asks GitHub's API for a release or two, however
  # many releases there are; reading every release since the marker grew with each one.
  history="$work/history.git"
  remote="${GITHUB_SERVER_URL:-https://github.com}/$repository"
  # unknown <message...>: the cutoff cannot be derived, so the rule refuses rather than passes.
  unknown() {
    echo "::error::UNKNOWN: $*, so the issue-key rule's cutoff is unknown; it is refused, not passed" >&2
    key_status=2
  }
  if ! git clone -q --bare --filter=tree:0 --single-branch --no-tags --branch "$base_ref" "$remote" \
    "$history" 2> "$work/git-error"; then
    unknown "git could not read $base_ref's history ($(head -n 1 "$work/git-error"))"
  elif ! git -C "$history" cat-file -e "$skill_commit^{commit}" 2> /dev/null; then
    unknown "$base_ref's history does not hold the commit that added $cutoff_file"
  elif ! git -C "$history" ls-remote origin 'refs/tags/legion-v*' > "$work/tag-refs" 2> "$work/git-error"; then
    unknown "git could not list the legion-v tags ($(head -n 1 "$work/git-error"))"
  elif [ ! -s "$work/tag-refs" ]; then
    # The repository has hundreds of legion-v tags, and release-push.sh starts no release line
    # without one, so an empty listing is a read that went wrong (a renamed prefix, an empty
    # answer), never a repository with no release yet.
    unknown "the remote lists no legion-v tag"
  elif ! awk '$2 !~ /\^\{\}$/ { print "create " $2 " " $1 }' "$work/tag-refs" |
      git -C "$history" update-ref --stdin 2> /dev/null &&
    ! git -C "$history" fetch -q --no-tags origin '+refs/tags/legion-v*:refs/tags/legion-v*' 2> "$work/git-error"; then
    unknown "git could not fetch the legion-v tags ($(head -n 1 "$work/git-error"))"
  else
    git -C "$history" tag -l 'legion-v*' --contains "$skill_commit" --sort=v:refname |
      awk '/^legion-v[0-9]+\.[0-9]+\.[0-9]+$/' > "$work/containing"
    first_tag='' first_published=''
    while IFS= read -r tag; do
      # A tag can exist before its release does, and a draft is no release: either is skipped.
      # A 404 is GitHub's answer that the release does not exist, not a refusal to retry, so the
      # shell retry_fetch runs exits 0 on a 404: that tag costs one call, and a read that got no
      # answer (a 5xx, a reset, a timeout) is retried as every read here is. The code is the
      # response's own status line, the first line `gh api -i` writes on standard output
      # (`HTTP/2.0 404 Not Found`), which no body can write; gh's standard error is not read for
      # it, since gh puts the API's message in front of its `(HTTP <code>)` there, and a message
      # holding a newline after `(HTTP 404)` ends a line with it (dispatch://INFRA-1545, round
      # 52). The body follows the headers' blank line. `[ -z "$response" ] ||` keeps retry_fetch's
      # notice about an attempt's empty output out of the log: a read that got no response exits
      # non-zero, and retry_fetch never puts a failed attempt's output on standard output, so the
      # empty line printf would write for it reaches nothing but that notice. `|| true` on the
      # status-line read below lets an answer with no status line at all reach the `no 200 status
      # line` UNKNOWN rather than end the script.
      # The words UNKNOWN names are gh's last line of standard error in the ladder's last attempt,
      # each control character a space: retry_fetch keeps each attempt's standard error apart in
      # the directory this read names in CI_RETRY_ATTEMPT_DIR, a directory for each tag, and the
      # attempt with the highest number there is the last one the ladder made (after a wait, the
      # second ladder's last). On an HTTP error that line usually carries gh's own `(HTTP <code>)`,
      # and it can be a hint gh adds after it. That file holds the command's standard error and
      # nothing else, so no line of retry_fetch's own, and no marker of its stop-commands blocks,
      # can be the line UNKNOWN names, while gh's words still reach the log inside each attempt's
      # block, where gh_wait_reset reads a rate limit's refusal in them; --stderr would send every
      # attempt's lines, retry_fetch's own among them, to one file rather than to the log. So the
      # shell retry_fetch runs holds the 404 rule above and nothing else. A ladder that made no
      # attempt leaves no file, and UNKNOWN then names no words.
      attempt_dir=$(mktemp -d "$work/release-read.XXXXXX")
      # shellcheck disable=SC2016 # the shell retry_fetch runs expands $1, $response and the rest
      if ! CI_RETRY_ATTEMPT_DIR="$attempt_dir" gh_wait_reset retry_fetch "the release of $tag" 30 -- bash -c \
        'response=$(gh api "$1" -i); status=$?
         [ -z "$response" ] || printf "%s\n" "$response"
         read -r proto code _ <<< "$response"
         [ "$status" -eq 0 ] || { [[ $proto == HTTP/* ]] && [ "$code" = 404 ]; } || exit "$status"' \
        release-read "repos/$repository/releases/tags/$tag" > "$work/response"; then
        last=$(last_attempt "$attempt_dir")
        unknown "GitHub did not answer for the release of $tag ($([ "$last" -eq 0 ] || tail -n 1 "$attempt_dir/stderr.$last" | tr -d '\n' | tr '[:cntrl:]' ' '))"
        break
      fi
      read -r release_proto release_code _ < "$work/response" || true
      if [[ $release_proto == HTTP/* ]] && [ "$release_code" = 404 ]; then continue; fi
      if ! [[ $release_proto == HTTP/* && $release_code == 200 ]]; then
        unknown "GitHub answered the release of $tag with no 200 status line ($(head -n 1 "$work/response"))"
        break
      fi
      sed '1,/^\r\{0,1\}$/d' "$work/response" > "$work/release"
      published=$(jq -r 'select(.draft == false) | .published_at // empty' "$work/release")
      [ -n "$published" ] || continue
      if [ -z "$first_tag" ]; then
        first_tag=$tag first_published=$published
        continue
      fi
      if [[ $published < $first_published ]]; then
        unknown "$tag was published at $published, before $first_tag at $first_published, so the" \
          "legion-v versions are not in publish order and the lowest one is not the earliest"
      fi
      break
    done < "$work/containing"
    if [ "$key_status" -eq 0 ] && [ -n "$first_tag" ]; then
      cutoff=$first_published
      echo "check-pr-text: the issue-key rule is active since $first_tag, published $first_published"
    elif [ "$key_status" -eq 0 ]; then
      echo "check-pr-text: the issue-key rule is inactive: no legion-v* release contains the commit" \
        "that added $cutoff_file yet"
    fi
  fi
fi
opened=$(jq -r '.createdAt // empty' "$live")
if [ -n "$cutoff" ] && [ -n "$opened" ] && [[ $opened < $cutoff ]]; then
  echo "check-pr-text: #$number was opened at $opened, before the issue-key rule's cutoff, so it" \
    "is not read for issue keys"
elif [ -n "$cutoff" ]; then
  keyed=$(mktemp -d)
  lines_only=$(mktemp -d)
  trap 'rm -rf "$text" "$work" "$keyed" "$lines_only"' EXIT
  cp "$text/title" "$text/body" "$keyed/"
  for kind in "${kinds[@]}"; do cp -r "$text/$kind" "$keyed/$kind"; done
  mkdir "$keyed/commit" "$keyed/added"
  # THE DIFF READING. A diff (one new commit's, or the net diff) is staged as one entry for each
  # path it touches: <stage>/<i>.patch, its patch, with <i>.status (added, renamed, copied, removed
  # or modified), <i>.path and <i>.old (the path before a rename or a copy, else empty), and
  # <stage>/count. GitHub's REST answer is read first. Where it does not hold the whole diff, git
  # reads the same diff from the pull request's head, which it never truncates. Then carry.awk
  # (written below) writes each entry's added lines at their line numbers in the new file, every
  # other line empty, with each issue-key-shaped word that a removed line also holds blanked as
  # <carried>: one removed occurrence carries one added one. The pool is every new commit's removed
  # lines together, across their files and commits, so a key moved, a line re-worded around its
  # key, or a line one commit removes and a later one puts back (as `jj split` divides a move) is
  # not new text, and a second copy of it is; the net diff, read for a merge, is its own pool.
  # carry.awk runs under LC_ALL=C, so it reads bytes, as its words are defined.
  : > "$work/git-error"
  cat > "$work/carry.awk" <<'AWK'
# scan <line> <collect>: in collect mode, counts each key-shaped word of the line as one the diff
# removes; else the line with each one a removed occurrence carries blanked, and the count of
# those none carries in `uncarried`. A key-shaped word is an upper-case run, a "-" and digits, with
# an ASCII character that is no letter or digit (or the line's edge) on either side, so a key in a
# Dispatch link is one too.
# Every other character, a non-ASCII letter or mark among them, counts as a letter, so this finds
# a word only where the sixth rule's locale-aware [^[:alnum:]] boundary finds a key too: a removed
# word that rule would not read as a key never carries an added one it would. The cost runs the
# safe way: a key beside non-ASCII punctuation (a curly quote, a no-break space) is no word here,
# so it is never carried and rule 6 reads it as new.
function scan(line, collect,    out, i, n, c, prev, j, k, tok) {
  out = ""; n = length(line); i = 1
  while (i <= n) {
    c = substr(line, i, 1)
    prev = (i == 1) ? "" : substr(line, i - 1, 1)
    if (index(upper, c) > 0 && (prev == "" || index(apart, prev) > 0)) {
      j = i
      while (j <= n && index(upper digits, substr(line, j, 1)) > 0) j++
      if (j <= n && substr(line, j, 1) == "-") {
        k = j + 1
        while (k <= n && index(digits, substr(line, k, 1)) > 0) k++
        if (k > j + 1 && (k > n || index(apart, substr(line, k, 1)) > 0)) {
          tok = substr(line, i, k - i)
          if (take(tok, collect)) out = out "<carried>"; else out = out tok
          i = k
          continue
        }
      }
    }
    out = out c
    i++
  }
  return out
}
function take(tok, collect) {
  if (collect) { carried[tok]++; return 0 }
  if (carried[tok] > 0) { carried[tok]--; return 1 }
  uncarried++
  return 0
}
BEGIN {
  upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"; digits = "0123456789"
  # apart: the ASCII characters that are no letter or digit, the one set that bounds a word.
  apart = ""
  for (code = 1; code < 128; code++) {
    ch = sprintf("%c", code)
    if (index(upper tolower(upper) digits, ch) == 0) apart = apart ch
  }
  # mode=path: whether a renamed or copied path's words are all carried by its old path's.
  if (mode == "path") {
    scan(ENVIRON["OLD_PATH"], 1)
    scan(ENVIRON["NEW_PATH"], 0)
    print (uncarried ? "new" : "carried")
    exit
  }
  # Every stage the list names (`<stage><TAB><count>` a line), as one pool: first every removed
  # line of every stage, then each stage's added lines.
  while ((getline entry < stages) > 0) {
    split(entry, field, "\t")
    nstages++; stage_dir[nstages] = field[1]; stage_count[nstages] = field[2] + 0
  }
  close(stages)
  for (s = 1; s <= nstages; s++) {
    for (i = 1; i <= stage_count[s]; i++) {
      file = stage_dir[s] "/" i ".patch"; started = 0
      while ((getline line < file) > 0) {
        if (line ~ /^@@ /) { started = 1; continue }
        if (started && substr(line, 1, 1) == "-") scan(substr(line, 2), 1)
      }
      close(file)
    }
  }
  for (s = 1; s <= nstages; s++) {
    for (i = 1; i <= stage_count[s]; i++) {
      file = stage_dir[s] "/" i ".patch"; out = stage_dir[s] "/" i ".added"; started = 0; n = 0; written = 0
      printf "" > out
      while ((getline line < file) > 0) {
        # A typechange's patch holds two sections; the second's header lines, its `+++ b/<path>`
        # among them, are no added line. (The removed-line pass above needs no reset: the only
        # header line of a second section that starts with "-" is `--- /dev/null`, which holds no
        # word.)
        if (line ~ /^diff --git /) { started = 0; continue }
        if (line ~ /^@@ /) {
          split(line, parts, " "); split(parts[3], plus, ",")
          n = substr(plus[1], 2) + 0; started = 1
          continue
        }
        if (!started) continue
        first = substr(line, 1, 1)
        if (first == "+") {
          while (written < n - 1) { print "" > out; written++ }
          print scan(substr(line, 2), 0) > out
          written++; n++
        } else if (first == " ") n++
      }
      close(file); close(out)
    }
  }
}
AWK
  # stage_rest <pages> <stage> <label>: stages each file GitHub listed in <pages> (one JSON object
  # a page, each with its .files), in one read of the pages. Fails at the first file that adds
  # lines GitHub returned no patch for, or when the pages do not read as that, setting `reason` to
  # name it within <label>.
  stage_rest() {
    local pages=$1 stage=$2 label=$3 i=0 file_status additions has_patch name old patch
    if ! jq -s -j '[.[].files[]][] | .status, "\u0000", (.additions | tostring), "\u0000",
        (.patch != null | tostring), "\u0000", .filename, "\u0000", (.previous_filename // ""),
        "\u0000", ((.patch // "") | @base64), "\u0000"' "$pages" > "$stage/fields" 2> /dev/null; then
      reason="GitHub's files of $label do not read as a list of files"
      return 1
    fi
    while IFS= read -r -d '' file_status && IFS= read -r -d '' additions &&
      IFS= read -r -d '' has_patch && IFS= read -r -d '' name && IFS= read -r -d '' old &&
      IFS= read -r -d '' patch; do
      i=$((i + 1))
      if [ "$additions" -gt 0 ] && [ "$has_patch" != true ]; then
        reason="GitHub returned no patch for file $i of $label"
        return 1
      fi
      printf '%s' "$file_status" > "$stage/$i.status"
      printf '%s' "$name" > "$stage/$i.path"
      printf '%s' "$old" > "$stage/$i.old"
      base64 -d <<< "$patch" | tr -d '\000' > "$stage/$i.patch"
    done < "$stage/fields"
    echo "$i" > "$stage/count"
  }
  # pr_commit <sha>: whether $history holds that commit of the pull request, having fetched the
  # pull request's head (refs/pull/<number>/head) without blobs the first time, and the commit by
  # its id when that ref has moved past it. Each blob a later diff reads comes from the same
  # anonymous remote, the partial clone's own. A failure leaves git's message in
  # $work/git-error.
  pr_fetched=''
  pr_commit() {
    if [ -z "$pr_fetched" ]; then
      pr_fetched=yes
      git -C "$history" fetch -q --filter=blob:none --no-tags origin \
        "+refs/pull/$number/head:refs/pull/$number/head" 2> "$work/git-error" || true
    fi
    git -C "$history" cat-file -e "$1^{commit}" 2> /dev/null ||
      git -C "$history" fetch -q --filter=blob:none --no-tags origin "$1" 2> "$work/git-error"
  }
  # stage_git <from> <to> <stage>: stages the diff between two commits as git reads it, renames
  # found as GitHub finds them (-M): one whole diff, which fetches every blob at once, split at its
  # `diff --git` headers into sections and paired, in order, with the entries --name-status lists:
  # one section an entry, but two for a typechange (T, a change between a regular file, a symlink
  # and a submodule entry), whose patch is the old one removed and the new one added. A count that
  # differs, or a split or a copy that fails, is refused rather than paired wrong.
  stage_git() {
    local from=$1 to=$2 stage=$3 i=0 s=0 take code old name file_status sections
    rm -rf "$stage" && mkdir -p "$stage/sections"
    # A NUL byte is dropped, as the REST path drops it: git reads a file as text when its first
    # NUL comes past byte 8000, and the check's grep -I would skip a staged file that kept it.
    git -C "$history" diff --no-color --no-ext-diff -M -U0 "$from" "$to" 2> "$work/git-error" |
      tr -d '\000' > "$work/whole.patch" || return 1
    git -C "$history" diff -M -z --name-status "$from" "$to" > "$work/name-status" 2> "$work/git-error" ||
      return 1
    # Inside a hunk every line starts with " ", "+", "-" or "\", so a line that starts with
    # "diff --git " is a header.
    if ! sections=$(awk -v dir="$stage/sections" '/^diff --git / { if (out != "") close(out); i++; out = dir "/" i }
      i { print > out } END { print i + 0 }' "$work/whole.patch") || ! [[ $sections =~ ^[0-9]+$ ]]; then
      echo "git's diff could not be split into its file sections" > "$work/git-error"
      return 1
    fi
    while IFS= read -r -d '' code; do
      old=''
      case $code in R* | C*) IFS= read -r -d '' old ;; esac
      IFS= read -r -d '' name
      i=$((i + 1))
      case $code in
        A) file_status=added ;;
        R*) file_status=renamed ;;
        C*) file_status=copied ;;
        D) file_status=removed ;;
        *) file_status=modified ;;
      esac
      printf '%s' "$file_status" > "$stage/$i.status"
      printf '%s' "$name" > "$stage/$i.path"
      printf '%s' "$old" > "$stage/$i.old"
      take=1
      [ "$code" != T ] || take=2
      : > "$stage/$i.patch"
      while [ "$take" -gt 0 ]; do
        s=$((s + 1))
        if [ -e "$stage/sections/$s" ] && ! cat "$stage/sections/$s" >> "$stage/$i.patch"; then
          echo "section $s of git's diff could not be copied into entry $i's patch" > "$work/git-error"
          return 1
        fi
        take=$((take - 1))
      done
    done < "$work/name-status"
    if [ "$sections" -ne "$s" ]; then
      echo "git's diff holds $sections file sections and its name list $i entries, which take $s" \
        > "$work/git-error"
      return 1
    fi
    echo "$i" > "$stage/count"
  }
  # unread <reason>: neither GitHub nor git holds the whole diff, so the lines it adds cannot all
  # be read: UNKNOWN, and refused.
  unread() {
    echo "::error::UNKNOWN: $1, and git could not read it either ($(head -n 1 "$work/git-error")), so" \
      "the lines it adds cannot all be read; it is refused, not passed" >&2
    key_status=2
  }
  # carry_stages <stage>...: carry.awk over those stages as one pool (THE DIFF READING above), which
  # writes each entry's added lines, carried words blanked, to <stage>/<i>.added.
  carry_stages() {
    local stage
    for stage in "$@"; do printf '%s\t%s\n' "$stage" "$(< "$stage/count")"; done > "$work/stages"
    LC_ALL=C awk -v stages="$work/stages" -f "$work/carry.awk"
  }
  # place_stage <stage> <part>: each staged entry's added lines under <part>/<path>: in $keyed when
  # the path is new text (an added file, or a renamed or copied one whose path holds a word its old
  # path does not carry), and in $lines_only otherwise. A removed file adds nothing; its removed
  # lines still carry.
  place_stage() {
    local stage=$1 part=$2 count i file_status name old dest
    count=$(< "$stage/count")
    for ((i = 1; i <= count; i++)); do
      file_status=$(< "$stage/$i.status")
      [ "$file_status" != removed ] || continue
      name=$(< "$stage/$i.path")
      old=$(< "$stage/$i.old")
      case $file_status in
        added) dest="$keyed/$part/$name" ;;
        renamed | copied)
          if [ "$(OLD_PATH=$old NEW_PATH=$name LC_ALL=C awk -v mode=path -f "$work/carry.awk")" = carried ]; then
            dest="$lines_only/$part/$name"
          else
            dest="$keyed/$part/$name"
          fi
          ;;
        *) dest="$lines_only/$part/$name" ;;
      esac
      mkdir -p "$(dirname "$dest")"
      mv "$stage/$i.added" "$dest"
    done
  }
  jq -r --arg cutoff "$cutoff" '.[] | select(.committer.date >= $cutoff) | .sha' \
    "$commits_json" > "$work/new-commits"
  merges=0
  # A merge commit's message is read with the pull request's own branch and its base branch each
  # written <head branch> and <base branch>: the daemon names an issue's branch after its key, and
  # a forward merge's message names both (the worker skill's `Merge <base> into <branch>`, GitHub's
  # "Update branch" `Merge branch 'main' into <branch>`, git's `Merge branch 'x' into <branch>`),
  # so a branch name, which this rule does not read, is not read through a merge's message either.
  # Any other commit's message is read as written: a branch named after a key does not hide that
  # key in a message a person wrote. A ref is replaced only where it stands whole: no letter,
  # digit, `-`, `_` or `.` before it (a `/` may be, as in `origin/<branch>`), and none of those or
  # a `/` after it, so a longer branch that holds the ref (legion/<KEY>-123 beside
  # legion/<KEY>-12) keeps its key, and rule 6 reads it. The boundary characters are captured and
  # put back, since jq builds differ on look-around; each replace runs twice, for two refs one
  # character apart, whose shared boundary one pass consumes.
  head_ref=$(jq -r '.headRefName // ""' "$live")
  commit_stages=()
  commit_parts=()
  while IFS= read -r sha; do
    short=${sha:0:12}
    parents=$(jq -r --arg sha "$sha" '.[] | select(.sha == $sha) | .parents' "$commits_json")
    merge=false
    if [ "$parents" -gt 1 ]; then merge=true; fi
    jq -r --arg sha "$sha" --arg head "$head_ref" --arg base "$base_ref" --argjson merge "$merge" '
        def literal: gsub("(?<c>[\\[\\].*+?^${}()|\\\\/-])"; "\\\(.c)");
        def unbranch($ref; $as):
          if $ref == "" then .
          else ("(?<pre>^|[^A-Za-z0-9_.-])" + ($ref | literal) + "(?<post>[^A-Za-z0-9_./-]|$)") as $re
            | gsub($re; "\(.pre)\($as)\(.post)") | gsub($re; "\(.pre)\($as)\(.post)") end;
        .[] | select(.sha == $sha) | .message
        | if $merge then unbranch($head; "<head branch>") | unbranch($base; "<base branch>") else . end' \
      "$commits_json" | tr -d '\000' > "$keyed/commit/$short"
    if [ "$merge" = true ]; then
      merges=$((merges + 1))
      continue
    fi
    stage="$work/stage-$short"
    mkdir "$stage"
    gh_wait_reset retry_fetch "the files of commit $short" 30 -- \
      gh api "repos/$repository/commits/$sha?per_page=100" --paginate > "$work/commit-$short"
    files=$(jq -s '[.[].files[]] | length' "$work/commit-$short")
    listed=$(jq -s '[.[].files[] | .changes] | add // 0' "$work/commit-$short")
    total=$(jq -s '.[0].stats.total // -1' "$work/commit-$short")
    reason=''
    if [ "$listed" -ne "$total" ]; then
      reason="commit $short changes $total lines, and GitHub listed $listed of them in $files files"
    else
      stage_rest "$work/commit-$short" "$stage" "commit $short" || true
    fi
    if [ -n "$reason" ]; then
      if pr_commit "$sha" && stage_git "$sha^" "$sha" "$stage"; then
        echo "check-pr-text: $reason, so git reads that commit instead"
      else
        unread "$reason"
        continue
      fi
    fi
    commit_stages+=("$stage")
    commit_parts+=("added/$short")
  done < "$work/new-commits"
  if [ ${#commit_stages[@]} -gt 0 ]; then
    carry_stages "${commit_stages[@]}"
    for i in "${!commit_stages[@]}"; do place_stage "${commit_stages[i]}" "${commit_parts[i]}"; done
  fi
  # The net diff, once, for the merges above: the files route lists 100 a page, up to GitHub's
  # limit of 3000 files, and the pull request route totals them. A list short of those totals, or
  # a file with no patch, is read from git instead: the diff from where the head leaves the base
  # branch to the head. Its hits are `files:<path>:<line>`.
  if [ "$merges" -gt 0 ]; then
    stage="$work/stage-net"
    mkdir "$stage"
    gh_wait_reset retry_fetch "the files of #$number" 30 -- \
      gh api "repos/$repository/pulls/$number/files?per_page=100" --paginate > "$work/pr-files-pages"
    jq -s '{files: [.[][]]}' "$work/pr-files-pages" > "$work/pr-files"
    files=$(jq '.files | length' "$work/pr-files")
    listed=$(jq '[.files[] | .changes] | add // 0' "$work/pr-files")
    want_files=$(jq '.changedFiles // -1' "$live")
    want_lines=$(jq '(.additions // -1) + (.deletions // 0)' "$live")
    reason=''
    if [ "$files" -ne "$want_files" ] || [ "$listed" -ne "$want_lines" ]; then
      reason="#$number holds $merges merge commit(s), so its net diff is read, and GitHub listed $files"
      reason+=" of its $want_files files and $listed of its $want_lines changed lines"
    else
      stage_rest "$work/pr-files" "$stage" "#$number's net diff" || true
    fi
    if [ -n "$reason" ]; then
      if pr_commit "$head" &&
        fork=$(git -C "$history" merge-base "refs/heads/$base_ref" "$head" 2> "$work/git-error") &&
        stage_git "$fork" "$head" "$stage"; then
        echo "check-pr-text: $reason, so git reads the net diff instead"
      else
        unread "$reason"
        stage=''
      fi
    fi
    if [ -n "$stage" ]; then
      carry_stages "$stage"
      place_stage "$stage" net
    fi
  fi
  # Two runs of rule 6: one over the title, body, items, commit messages and the files the
  # new commits (or the net diff) add, or rename to a path with a word its old path lacks, whose
  # paths are new text too; one over the lines they add to files they only change, whose paths are
  # not.
  for run in keyed lines_only; do
    dir=${!run}
    [ "$run" = lines_only ] && [ -z "$(ls -A "$dir")" ] && continue
    if [ "$run" = keyed ]; then paths_flag=yes; else paths_flag=no; fi
    run_status=0
    PRIVATE_NAME_RULES=keys PRIVATE_NAME_CHECK_PATHS=$paths_flag "$script_dir/check-private-names.sh" "$dir" 2>&1 |
      sed -E -e "s|$dir/||g" -e "s#(^|[:=])$kind_pattern/([0-9]+)#\\1\\2:\\3#g" \
        -e "s#(^|[:=])commit/([0-9A-Za-z_-]+)#\\1commit:\\2#g" -e "s#(^|[:=])added/([0-9A-Za-z_-]+)/#\\1commit:\\2:#g" \
        -e "s#(^|[:=])net/#\\1files:#g" >&2 \
      || run_status=$?
    if [ "$run_status" -gt "$key_status" ]; then key_status=$run_status; fi
  done
fi

if [ "$key_status" -gt "$status" ]; then status=$key_status; fi
if [ "$status" -eq 0 ] && [ "$title_status" -ne 0 ]; then
  exit 1
fi
exit "$status"
