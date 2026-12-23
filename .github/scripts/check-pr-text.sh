#!/usr/bin/env bash
set -euo pipefail

event=${GITHUB_EVENT_PATH:?GITHUB_EVENT_PATH must name the pull request event payload}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
list_only=${PR_TEXT_LIST_ONLY:-no}
case $list_only in
  yes) mode=list-only name_rules=terms rules='["4"]' ;;
  no) mode=with-list name_rules=all rules='["title","1","2","3","4"]' ;;
  *)
    echo "::error::check-pr-text: PR_TEXT_LIST_ONLY must be yes or no" >&2
    exit 2
    ;;
esac
if [ "${PRIVATE_NAME_PUBLIC_ONLY:-no}" = yes ]; then
  if [ "$list_only" = yes ]; then
    echo "::error::check-pr-text: PR_TEXT_LIST_ONLY=yes and PRIVATE_NAME_PUBLIC_ONLY=yes: a" \
      "list-only run applies the deployment's list alone and a public-only run holds none, so the" \
      "two together apply no rule" >&2
    exit 2
  fi
  mode=public-only rules='["title","1","2","3"]'
fi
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
updated_at=$(jq -c '.updatedAt // null' "$live")
title_status=0
if [ "$list_only" = no ] && ! grep -qE '^[a-z]+(\([^)]+\))?!?: .+' "$text/title"; then
  echo "::error::PR title must be a conventional commit subject (type(scope): summary). Squash merges use the PR title as the commit subject, and the release workflows version from conventional subjects — this repository's squash merges write an empty body, so the title is the only text they read."
  title_status=1
fi
if [ "$list_only" = no ] && grep -qiE '\[(skip ci|ci skip|no ci|skip actions|actions skip)\]' "$text/title"; then
  echo "::error::PR title holds a CI skip marker ([skip ci], [ci skip], [no ci], [skip actions] or [actions skip]). A squash merge into main takes the title as the commit subject, and GitHub starts no push run of a commit that holds one, so main's own push workflows would not run for it."
  title_status=1
fi

git_unknown() {
  echo "::error::UNKNOWN: git could not read $1 ($(head -n 1 "$work/git-error")), so the pull" \
    "request's commits cannot all be checked; it is refused, not passed" >&2
  exit 2
}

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
  jq '[.commits.nodes[].message]' "$reads" > "$commits_json"
else
  echo "check-pr-text: GitHub's GraphQL comparison of $base_ref with $head listed $compare_read" \
    "commits, so git reads them instead"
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
  range="refs/heads/$base_ref..$head"
  if ! GIT_NO_LAZY_FETCH=1 git -C "$clone" log -z --reverse --date-order --no-show-signature \
    --no-mailmap --format='%H%n%B' "$range" > "$work/git-commits" 2> "$work/git-error" ||
    ! listed_commits=$(GIT_NO_LAZY_FETCH=1 git -C "$clone" rev-list --count "$range" 2> "$work/git-error"); then
    git_unknown "the commits from $base_ref to $head"
  fi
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

trusted='(.author.__typename // "") == "Bot" or (.authorAssociation // "" | IN("OWNER", "MEMBER", "COLLABORATOR"))'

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
while IFS=$'\t' read -r -u 3 thread thread_id listed total more cursor; do
  jq -c --argjson thread "$thread" '.threads.nodes[$thread - 1].comments.nodes[]' "$reads" \
    > "$work/thread-nodes"
  attempt=1
  while :; do
    while [ "$more" = true ]; do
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

kind_pattern="($(IFS='|'; echo "${kinds[*]}"))"
pipe=(0 0)
PRIVATE_NAME_BARE_HOSTS=yes PRIVATE_NAME_RULES=$name_rules "$script_dir/check-private-names.sh" "$text/title" "$text/body" "$text/branch" "$text/commits" \
  "${kinds[@]/#/$text/}" 2>&1 | sed -E -e "s|$text/||g" -e "s#(^|[:=])$kind_pattern/([0-9]+)#\\1\\2:\\3#g" \
  > "$work/report" || pipe=("${PIPESTATUS[@]}")
status=${pipe[0]}
if [ "${pipe[1]}" -ne 0 ]; then status=2; fi
no_receipt() {
  status=2
  echo "::error::check-pr-text: $1, so this run has no verdict and prints no receipt" || true
}
if ! cat "$work/report"; then no_receipt "the check's report could not be printed"; fi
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
if [ "$status" -ne 0 ] && grep -q -E "(^|[:=])$kind_pattern:[0-9]+:" "$work/report"; then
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
  } || true
fi

if [ "$status" -eq 0 ] && [ "$title_status" -ne 0 ]; then
  exit 1
fi
exit "$status"
