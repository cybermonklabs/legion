#!/usr/bin/env bash
# Release only a main tree for which the configured merge bot published a full-suite pass.
# The merge train can test the same Git tree under a different commit ID.
set -euo pipefail

if [[ -n ${RELEASE_TREE_CHECK_GH:-} ]]; then
  gh_read() { "$RELEASE_TREE_CHECK_GH" "$@"; }
else
  # shellcheck source=.github/scripts/gh-read.sh
  source "$(dirname "${BASH_SOURCE[0]}")/gh-read.sh"
  gh_read() { gh_wait_reset gh "$@"; }
fi

[[ ${GITHUB_REF:-} == refs/heads/main ]] || exit 0
commit=${GITHUB_SHA:-}
poster=${LEGION_FULL_SUITE_STATUS_ACTOR_ID:-}
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo '::error::Invalid receiving source SHA.' >&2; exit 2; }
[[ $poster =~ ^[1-9][0-9]*$ ]] || {
  echo '::error::Set LEGION_FULL_SUITE_STATUS_ACTOR_ID to the GitHub bot user ID.' >&2
  exit 2
}

git fetch --no-tags --depth=1 origin +refs/heads/main:refs/remotes/origin/main
if [[ $commit != "$(git rev-parse --verify 'refs/remotes/origin/main^{commit}')" ]]; then
  # Main can advance while this run waits. Check the receiving commit, not the new tip.
  depth=()
  if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
    depth+=(--unshallow)
  fi
  git fetch --no-tags --filter=tree:0 "${depth[@]}" origin +refs/heads/main:refs/remotes/origin/main
  if ! git merge-base --is-ancestor "$commit" refs/remotes/origin/main; then
    echo '::notice::The release run source is not in main history.' >&2
    exit 0
  fi
fi
tree=$(git rev-parse --verify "$commit^{tree}")

repo=$GITHUB_REPOSITORY

full_suite_status() {
  gh_read api --paginate "repos/$repo/commits/$1/statuses?per_page=100" |
    jq -rs --arg poster "$poster" '
      if length == 0 then error("missing commit status response") else . end
      | [.[] | if type == "array" then .[] else error("invalid commit status page") end
         | select(.context == "legion/full-suite" and (.creator.id | type == "number" and tostring == $poster))]
      | first
      | if . == null then "missing"
        elif .state == "success" and (.target_url | if type == "string"
               then test("^https://[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]+)?([/?#]|$)")
               else false end) then "passed"
        else "not-passed" end'
}

accept_tree() {
  printf 'Tree %s passed the full suite at %s.\n' "$tree" "$1" >&2
  printf 'tested=true\nrelease_sha=%s\n' "$commit"
}

status=$(full_suite_status "$commit")
case $status in
  passed)
    accept_tree "$commit"
    exit 0
    ;;
  not-passed)
    echo 'The full suite has not passed at the receiving commit.' >&2
    echo tested=false
    exit 0
    ;;
  missing) ;;
  *) exit 2 ;;
esac

# Ask only for commit and tree IDs. Read statuses separately, and only for matching trees.
query='
  query($owner: String!, $name: String!, $endCursor: String) {
    repository(owner: $owner, name: $name) {
      refs(refPrefix: "refs/heads/automation/merge-bot/", first: 100, after: $endCursor) {
        nodes { target { ... on Commit { oid tree { oid } } } }
        pageInfo { hasNextPage endCursor }
      }
    }
  }'
candidates=$(gh_read api --paginate graphql -f owner="${repo%%/*}" -f name="${repo#*/}" -f query="$query" |
  jq -rs --arg tree "$tree" '
    if length == 0 then error("missing train ref response") else . end
    | [.[] | if (.errors // []) != [] then error("cannot read train refs") else . end
       | .data.repository.refs.nodes
       | if type == "array" then .[] else error("invalid train ref page") end
       | .target | select(.tree.oid == $tree) | .oid]
    | unique[]')

while IFS= read -r head; do
  [[ -n $head ]] || continue
  [[ $head =~ ^[0-9a-f]{40}$ ]] || { echo 'Invalid tested head.' >&2; exit 2; }
  [[ $head != "$commit" ]] || continue
  status=$(full_suite_status "$head")
  if [[ $status == passed ]]; then
    accept_tree "$head"
    exit 0
  fi
done <<< "$candidates"

printf 'No passing full-suite status found for tree %s.\n' "$tree" >&2
echo tested=false
