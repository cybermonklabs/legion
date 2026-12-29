#!/usr/bin/env bash
# Check the title rule and all four rules in check-private-names.sh for edits admitted by the
# trusted Private names workflow. The deployment's term list is required.
#
# GITHUB_EVENT_PATH supplies the pull request number, its head and the repository's default branch.
# GitHub supplies the current title, body and branch. The check also reads issue comments, reviews
# and review comments from trusted authors (see "Who counts" below). The checks report locations,
# never the matched text. For a pull request into another branch, or if GitHub's commit list is
# short, git reads the commits as data in a bare clone without checking out the pull request.
#
# A completed scan emits one PR_TEXT_RECEIPT containing its rules, pull request number, event
# head and the updatedAt of the text GitHub returned. An incomplete scan or a missing term list
# fails without a receipt.
#
# Run with GITHUB_EVENT_PATH, GITHUB_REPOSITORY, GH_TOKEN and PRIVATE_NAME_TERMS.
# The edit cases are in check-private-names-terms.test.sh.
set -euo pipefail
export GIT_NO_REPLACE_OBJECTS=1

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
head=$(jq -er '.head.sha' "$pull")

commits_unknown() {
  echo "::error::UNKNOWN: $1, so the pull request's commits cannot all be checked" >&2
  exit 2
}

read_branch() {
  local branch
  branch=$(jq -er "$1"' | strings | select((contains("\u0000") or endswith("\n")) | not)' \
    "$2" 2> /dev/null) &&
    git check-ref-format "refs/heads/$branch" &&
    printf '%s\n' "$branch"
}
if ! default_branch=$(read_branch '.repository.default_branch' "$event"); then
  commits_unknown "the GitHub event has no valid repository default branch"
fi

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
# one whose total is above 1000 is read no further than its first page. For other target branches,
# git reads commits outside both that branch and the repository's default branch. If GitHub
# returns an error for the comparison, gh fails and the scan refuses the read.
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
    echo "::error::GitHub's GraphQL API did not answer the $operation read of #$number" \
      "($(head -n 1 "$work/gh-error")), so its text cannot be checked" >&2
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
    asked=$(jq -c --slurpfile live "$live" --arg default_branch "$default_branch" '. as $read
      | {full: false} + ({commits, comments, reviews, threads} | map_values(.more == true))
      | .commits = (.commits and $read.commits.total <= 1000
        and ($live[0].baseRefName == $default_branch))' "$reads")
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
    echo "::error::GitHub's GraphQL API reports $2, so not every one can be checked" >&2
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
if ! base_ref=$(read_branch '.baseRefName' "$live"); then
  commits_unknown "GitHub returned no valid target branch for #$number"
fi
# The receipt names the answer the text was read from; it is printed once the check has run.
updated_at=$(jq -c '.updatedAt // null' "$live")
title_status=0
bash "$script_dir/check-pr-title.sh" "$text/title" || title_status=1

# git_unknown <what>: a git read the commit list needs did not come back whole.
git_unknown() {
  commits_unknown "git could not read $1 ($(head -n 1 "$work/git-error"))"
}

# Use GitHub's comparison for a pull request into the default branch when the comparison is whole.
# Read from git for other target branches and incomplete lists.
commits_json="$work/commits.json"
compare_read=
if [ "$base_ref" = "$default_branch" ]; then
  broken=$(jq -r '.commits.broken // empty' "$reads")
  if [ -n "$broken" ]; then
    echo "::error::GitHub's GraphQL API answered no page $broken of the commits from $base_ref to $head," \
      "so they cannot all be checked" >&2
    exit 1
  fi
  compare_read=$(jq -r 'if (.commits.nodes | length) == .commits.total then "whole"
    else "\(.commits.nodes | length) of its \(.commits.total)" end' "$reads")
fi
if [ "$compare_read" = whole ]; then
  jq '[.commits.nodes[].message]' "$reads" > "$commits_json"
else
  # THE COMMITS. Git lists the event head's commits outside the target and default branches,
  # oldest first. It clones the target branch from GITHUB_SERVER_URL and fetches the pull request's
  # head (refs/pull/<number>/head), then the event's head by its id when that ref has moved.
  # For a different target branch, it also fetches the default branch from the same repository.
  # The clone and each fetch ask for no tree and no file (--filter=tree:0).
  # The reads need commits alone: `git log --no-mailmap` reads no .mailmap, which in a bare clone
  # it would take from HEAD's tree. They run with GIT_NO_LAZY_FETCH=1: the clone is partial, so a
  # read that met a missing object would fetch it by itself, the event's head with every tree of
  # its history, and the fetch by id would never run. The clone runs no automatic maintenance
  # (maintenance.auto=false): a fetch can start it in the background, where it writes into the
  # clone (a commit-graph, say) after the fetch returns, and a write that overlaps the EXIT trap's
  # removal can fail and replace the run's exit code. A shallow clone can produce matching
  # counts from an incomplete history. Before reading messages, reject local history overrides and
  # roots of the head or target that the default branch does not contain.
  if [ "$base_ref" = "$default_branch" ]; then
    echo "check-pr-text: GitHub's GraphQL comparison of $base_ref with $head listed $compare_read" \
      "commits, so git reads them instead"
  else
    echo "check-pr-text: git reads commits outside the target branch and $default_branch"
  fi
  clone="$work/clone.git"
  if ! git clone -q --bare --filter=tree:0 --single-branch --no-tags --branch "$base_ref" \
    -c maintenance.auto=false \
    "${GITHUB_SERVER_URL:-https://github.com}/$repository" "$clone" 2> "$work/git-error"; then
    git_unknown "$base_ref's history"
  fi
  git -C "$clone" fetch -q --filter=tree:0 --no-tags origin \
    "+refs/pull/$number/head:refs/pull/$number/head" 2> "$work/git-error" || true
  if ! GIT_NO_LAZY_FETCH=1 git -C "$clone" cat-file -e "$head^{commit}" 2> /dev/null &&
    ! git -C "$clone" fetch -q --filter=tree:0 --no-tags origin "$head" 2> "$work/git-error"; then
    git_unknown "#$number's head $head"
  fi
  target_ref="refs/heads/$base_ref"
  default_ref=$target_ref
  range=("$target_ref..$head")
  if [ "$base_ref" != "$default_branch" ]; then
    default_ref="refs/remotes/origin/$default_branch"
    if ! git -C "$clone" fetch -q --filter=tree:0 --no-tags origin \
      "refs/heads/$default_branch:$default_ref" 2> "$work/git-error"; then
      git_unknown "$default_branch's history"
    fi
    range+=("^$default_ref")
  fi
  if [ -e "$clone/info/grafts" ] || [ -L "$clone/info/grafts" ]; then
    commits_unknown "the Git clone contains info/grafts"
  fi
  if ! replacement=$(git -C "$clone" for-each-ref --count=1 --format='%(refname)' refs/replace/ \
    2> "$work/git-error"); then
    git_unknown "the clone's replacement refs"
  fi
  if [ -n "$replacement" ]; then
    commits_unknown "the Git clone contains refs/replace entries"
  fi
  if ! shallow=$(git -C "$clone" rev-parse --is-shallow-repository 2> "$work/git-error") ||
    [ "$shallow" != false ]; then
    commits_unknown "the Git history is shallow or its depth could not be verified"
  fi
  if ! GIT_NO_LAZY_FETCH=1 git -C "$clone" merge-base "$head" "$target_ref" \
    > /dev/null 2> "$work/git-error"; then
    commits_unknown "Git could not find a merge base for the event head and the target branch"
  fi
  if [ "$default_ref" != "$target_ref" ] &&
    ! GIT_NO_LAZY_FETCH=1 git -C "$clone" merge-base "$default_ref" "$target_ref" \
      > /dev/null 2> "$work/git-error"; then
    commits_unknown "Git could not find a merge base for the default branch and the target branch"
  fi
  if ! extra_roots=$(GIT_NO_LAZY_FETCH=1 git -C "$clone" rev-list --max-parents=0 \
    "$head" "$target_ref" "^$default_ref" -- 2> "$work/git-error"); then
    git_unknown "the roots of the commit history"
  fi
  if [ -n "$extra_roots" ]; then
    commits_unknown "the Git history includes roots outside the default branch"
  fi
  if ! GIT_NO_LAZY_FETCH=1 git -C "$clone" log -z --reverse --date-order --no-show-signature \
    --no-mailmap --format='%H%n%B' "${range[@]}" -- > "$work/git-commits" 2> "$work/git-error" ||
    ! listed_commits=$(GIT_NO_LAZY_FETCH=1 git -C "$clone" rev-list --count "${range[@]}" -- 2> "$work/git-error"); then
    git_unknown "the commits from $base_ref to $head"
  fi
  # Each record: the sha, then the message, which git ends with a newline that GitHub's message
  # does not carry.
  if ! jq -R -s 'def chomp: if endswith("\n") then .[:-1] | chomp else . end;
      split("\u0000")[:-1]
      | map(capture("\\A(?:[0-9a-f]{40}|[0-9a-f]{64})\n(?<message>[\\s\\S]*)\\z") | .message | chomp)' \
    "$work/git-commits" > "$commits_json" 2> "$work/git-error"; then
    git_unknown "the commits from $base_ref to $head as records"
  fi
  parsed_commits=$(jq length "$commits_json")
  if [ "$parsed_commits" != "$listed_commits" ]; then
    echo "git lists $listed_commits commits and $parsed_commits of its records parse" > "$work/git-error"
    git_unknown "the commits from $base_ref to $head whole"
  fi
  if [ "$listed_commits" -gt 1000 ]; then
    echo "check-pr-text: git lists $listed_commits commits from $base_ref to $head, past the 1000 that" \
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
long_defs='def long: .pageInfo.hasNextPage or (.nodes | length) != .totalCount;'
jq -c "$long_defs"' .threads.nodes[].comments | select(long | not) | .nodes[]' "$reads" \
  > "$work/review-comment-nodes"
jq -r "$long_defs"' .threads.nodes | to_entries[] | .key as $i | .value.id as $id | .value.comments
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
# Each command's exit is kept apart (pipefail alone gives sed's when sed fails too): a sed that
# failed lost the check's report, so the run has no verdict, which exit 2 says.
pipe=(0 0)
PRIVATE_NAME_BARE_HOSTS=yes PRIVATE_NAME_PUBLIC_ONLY=no PRIVATE_NAME_RULES=all \
  "$script_dir/check-private-names.sh" "$text/title" "$text/body" "$text/branch" "$text/commits" \
  "${kinds[@]/#/$text/}" 2>&1 | sed -E -e "s|$text/||g" -e "s#(^|[:=])$kind_pattern/([0-9]+)#\\1\\2:\\3#g" \
  > "$work/report" || pipe=("${PIPESTATUS[@]}")
status=${pipe[0]}
if [ "${pipe[1]}" -ne 0 ]; then status=2; fi
# no_receipt <why>: the run has no verdict. The status is set before anything is written, so a
# write that returns a failure too still leaves exit 2. A write to a closed pipe can end the shell
# by SIGPIPE first (exit 141): still red, and still no receipt.
no_receipt() {
  status=2
  echo "::error::check-pr-text: $1, so this run has no verdict and prints no receipt" || true
}
if ! cat "$work/report"; then no_receipt "the check's report could not be printed"; fi
# A receipt needs both the closing verdict and a positive count of terms read. No requested
# mode or successful exit by itself proves that the scan applied the entire rule set.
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
  elif [ "$verdict" -eq 1 ]; then
    if [ "$status" -eq 0 ]; then
      no_receipt "the check's report has no closing verdict"
    fi
  else
    read_terms=0
    report_has '^check-private-names: PRIVATE_NAME_TERMS: [1-9][0-9]* terms? read$' || read_terms=$?
    if [ "$read_terms" -eq 2 ]; then
      no_receipt "the check's report could not be read"
    elif [ "$read_terms" -eq 1 ]; then
      no_receipt "the check did not read the private term list"
    elif receipt=$(jq -cn --argjson number "$number" --arg head "$head" --argjson updated_at "$updated_at" \
      '{mode: "with-list", rules: ["title","1","2","3","4"],
        pull_request: $number, head_sha: $head, updated_at: $updated_at}') && [ -n "$receipt" ]; then
      if ! printf 'PR_TEXT_RECEIPT %s\n' "$receipt"; then
        no_receipt "the receipt could not be printed"
      fi
    else
      no_receipt "the receipt could not be written"
    fi
  fi
fi
# The footer is advice: a write of it that fails changes no exit (|| true keeps set -e from
# replacing the status with the write's).
if [ "$status" -ne 0 ] && grep -q -E "(^|[:=])$kind_pattern:[0-9]+:" "$work/report"; then
  {
    echo "  - a comment, review or review comment reported above is public on the pull request's page"
    echo "    now: delete each comment and review comment, since an edit keeps the old text in its"
    echo "    edit history, which anyone who can read the repository can open; a submitted review"
    echo "    cannot be deleted, so edit its body and delete the old revision from that history."
  } || true
fi

if [ "$status" -eq 0 ] && [ "$title_status" -ne 0 ]; then
  exit 1
fi
exit "$status"
