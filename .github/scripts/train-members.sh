#!/usr/bin/env bash
# train-members.sh [<base>]: oldest-first `<tested-head> <number> <member-merge>` rows for
# TRAIN=true. Run in the repository whose HEAD is GITHUB_SHA. The optional base is the
# edited-migrations-base.sh result, already fetched by priority-conflicts.sh; otherwise this
# script runs that helper within 180 seconds. GITHUB_REPOSITORY, RUNNER_TEMP and gh-read.sh's
# token and deadline inputs are required, as are the base helper's event and identity inputs.
#
# A gM train has a first-parent member-merge chain, optionally below a top merge onto main.
# Subjects identify candidate numbers and tested-head prefixes, but GitHub must bind each second
# parent to that pull request: by commit association, its current head, or its force-push history.
# The top merge's subject is never a member.
# A g-shaped server-side chain cannot prove completeness: a contained member has no merge of
# its own, so this shape is refused rather than silently checking only the explicit merges.
# The tested head is for text checks; conflict attribution needs the integrated merge and its
# first parent, since a tested head can contain several commits and other members' changes.
#
# Stdout holds complete rows only. Diagnostics go to stderr, with exit 1 for an unread or
# unsupported graph or GitHub answer, 2 for arguments, or gh_wait_reset's failed-read status.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

shape=unknown
fail() {
  echo "::error::train-members.sh cannot read the $shape train shape: $1" >&2
  exit 1
}

[ "$#" -le 1 ] || { echo 'usage: train-members.sh [<base>]' >&2; exit 2; }
[ "${TRAIN:-}" = true ] || fail 'TRAIN must be true'
head=${GITHUB_SHA:-}
[[ $head =~ ^[0-9a-f]{40}$ ]] || fail 'GITHUB_SHA must name the train head'
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name owner/repo}
temp=${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}
[ "$(git rev-parse HEAD)" = "$head" ] || fail 'HEAD is not GITHUB_SHA'
if [ "$#" -eq 1 ]; then
  base=$1
else
  status=0
  base=$(timeout -k 5 180 "$script_dir/edited-migrations-base.sh") || status=$?
  [ "$status" -eq 0 ] || fail "edited-migrations-base.sh did not read the base within 180 s (exit $status)"
fi
[[ $base =~ ^[0-9a-f]{40}$ ]] || fail 'the base is not a commit SHA'
[ "$(git merge-base "$head" refs/remotes/origin/main)" = "$base" ] || fail 'the base is not the merge base with main'

member='^Merge #([0-9]+) at ([0-9a-f]{7,40}) into merge group [0-9]+$'
line=$(git log --no-walk --format='%P%x09%s' "$head") || fail "git could not read $head"
IFS=$'\t' read -r parents subject <<<"$line"
read -r -a parent <<<"$parents"
start=$head
if [[ $subject == force-march:* ]]; then
  shape='g (server-side merges)'
  fail 'contained pull requests have no member merge, so the graph cannot establish the complete member list'
elif [[ $subject =~ $member ]]; then
  shape='gM member-merge chain'
elif [ "${#parent[@]}" -eq 2 ] && [ "${parent[0]}" = "$base" ]; then
  shape='gM top merge'
  start=${parent[1]}
else
  fail "commit $head is neither a member merge nor a top merge onto main"
fi
log=$(git log --first-parent --format='%H %P%x09%s' "$start" "^$base") || fail 'git could not list the member chain'
[ -n "$log" ] || fail 'the member chain is empty'
rows=()
declare -A seen=()
while IFS=$'\t' read -r commits subject; do
  read -r -a commit <<<"$commits"
  if [[ $subject == force-march:* ]]; then
    shape='g (server-side merges)'
    fail 'contained pull requests have no member merge, so the graph cannot establish the complete member list'
  fi
  [ "${#commit[@]}" -eq 3 ] || fail "commit ${commit[0]} is not a two-parent member merge"
  [[ $subject =~ $member ]] || fail "commit ${commit[0]} does not identify a member merge"
  number=${BASH_REMATCH[1]}
  prefix=${BASH_REMATCH[2]}
  [[ ${commit[2]} == "$prefix"* ]] || fail "member #$number does not name its merged parent's SHA"
  [ -z "${seen[$number]:-}" ] || fail "member #$number occurs twice"
  seen[$number]=yes
  rows=("${commit[2]} $number ${commit[0]}" "${rows[@]}")
done <<<"$log"
git merge-base --is-ancestor "${commit[1]}" "$base" || fail 'the member chain is not rooted on main'

work=$(mktemp -d "$temp/train-members.XXXXXX")
trap 'rm -rf "$work"' EXIT
for ((offset = 0; offset < ${#rows[@]}; offset += 100)); do
  printf '%s\n' "${rows[@]:offset:100}" | jq -Rn '[inputs | split(" ") | {head: .[0], number: (.[1] | tonumber)}]
    | to_entries | map(.value + {key: "c\(.key)", after: null, found: false, unbound: false})' > "$work/pending.json"
  while jq -e 'any(.[]; .unbound | not)' "$work/pending.json" > /dev/null; do
    # shellcheck disable=SC2016 # GraphQL owns $owner and $repo.
    jq -n --arg owner "${repository%%/*}" --arg repo "${repository#*/}" --slurpfile pending "$work/pending.json" '{
      operationName: "TrainMembers",
      query: ("query TrainMembers($owner:String!,$repo:String!){repository(owner:$owner,name:$repo){" +
        ($pending[0] | map(select(.unbound | not) | "\(.key):object(oid:\"\(.head)\"){...on Commit{oid associatedPullRequests(first:100,after:\(.after | tojson)){pageInfo{hasNextPage endCursor} nodes{number repository{nameWithOwner}}}}}") | join(" ")) + "}}"),
      variables: {owner: $owner, repo: $repo}}' > "$work/request.json"
    gh_wait_reset gh api graphql --input "$work/request.json" > "$work/answer.json"
    if ! jq -e --arg repository "$repository" --slurpfile answer "$work/answer.json" '
        if ($answer[0].errors // [] | length) != 0 then error("GitHub refused the associations") else
        map(if .unbound then . else . as $member | $answer[0].data.repository[.key] as $commit |
          $commit.associatedPullRequests as $pulls |
          if $commit.oid != .head or ($pulls.nodes | type) != "array" or
              ($pulls.pageInfo.hasNextPage | type) != "boolean" then
            error("unread association for tested head \(.head)")
          else
            .found = (.found or any($pulls.nodes[]; .number == $member.number and .repository.nameWithOwner == $repository)) |
            if $pulls.pageInfo.hasNextPage then
              if ($pulls.pageInfo.endCursor | type) != "string" or $pulls.pageInfo.endCursor == .after then
                error("association page for tested head \(.head) names no new cursor")
              else .after = $pulls.pageInfo.endCursor end
            elif .found then empty
            else .unbound = true end
          end end)
        end' "$work/pending.json" > "$work/next.json"; then
      fail 'GitHub did not completely bind the tested heads to their members'
    fi
    mv "$work/next.json" "$work/pending.json"
  done
  jq 'map(.after = null | .found = false)' "$work/pending.json" > "$work/next.json"
  mv "$work/next.json" "$work/pending.json"
  while [ "$(jq 'length' "$work/pending.json")" -gt 0 ]; do
    # shellcheck disable=SC2016 # GraphQL owns $owner and $repo.
    jq -n --arg owner "${repository%%/*}" --arg repo "${repository#*/}" --slurpfile pending "$work/pending.json" '{
      operationName: "TrainMemberHistory",
      query: ("query TrainMemberHistory($owner:String!,$repo:String!){repository(owner:$owner,name:$repo){" +
        ($pending[0] | map("\(.key):pullRequest(number:\(.number)){number headRefOid repository{nameWithOwner} timelineItems(first:100,itemTypes:[HEAD_REF_FORCE_PUSHED_EVENT],after:\(.after | tojson)){pageInfo{hasNextPage endCursor} nodes{__typename ...on HeadRefForcePushedEvent{beforeCommit{oid} afterCommit{oid}}}}}") | join(" ")) + "}}"),
      variables: {owner: $owner, repo: $repo}}' > "$work/request.json"
    gh_wait_reset gh api graphql --input "$work/request.json" > "$work/answer.json"
    if ! jq -e --arg repository "$repository" --slurpfile answer "$work/answer.json" '
        if ($answer[0].errors // [] | length) != 0 then error("GitHub refused the head history") else
        map(. as $member | $answer[0].data.repository[.key] as $pull |
          $pull.timelineItems as $history |
          if $pull.number != .number or $pull.repository.nameWithOwner != $repository then
            error("unread pull request identity for member #\(.number)")
          elif $pull.headRefOid == .head then empty
          elif ($history.nodes | type) != "array" or ($history.pageInfo.hasNextPage | type) != "boolean" then
            error("unread force-push history for member #\(.number)")
          else
            .found = (.found or any($history.nodes[]; .__typename == "HeadRefForcePushedEvent" and
              (.beforeCommit.oid == $member.head or .afterCommit.oid == $member.head))) |
            if $history.pageInfo.hasNextPage then
              if ($history.pageInfo.endCursor | type) != "string" or $history.pageInfo.endCursor == .after then
                error("force-push history for member #\(.number) names no new cursor")
              else .after = $history.pageInfo.endCursor end
            elif .found then empty
            else error("tested head \(.head) is neither the current nor a force-pushed head of member #\(.number)") end
          end)
        end' "$work/pending.json" > "$work/next.json"; then
      fail 'GitHub did not completely bind the tested heads to their members'
    fi
    mv "$work/next.json" "$work/pending.json"
  done
done
printf '%s\n' "${rows[@]}"
