#!/usr/bin/env bash
# Release only a main commit with a passing full-suite status or exact main-push CI receipt.
# A trusted merge-train status applies to the same Git tree even at a different commit.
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
[[ -z $poster || $poster =~ ^[1-9][0-9]*$ ]] || {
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

actions_list() {
  local endpoint=$1 rows=$2
  gh_read api --paginate "repos/$repo/$endpoint" |
    jq -ces --arg rows "$rows" '
      if length == 0 or any(.[]; type != "object" or (.[$rows] | type != "array"))
      then error("invalid GitHub \($rows) page") else . end
      | [.[] | .[$rows][]] as $entries
      | if any(.[]; .total_count != ($entries | length))
           or any($entries[]; type != "object" or (.id | type != "number" or . <= 0 or . != floor))
           or ($entries | unique_by(.id) | length) != ($entries | length)
        then error("incomplete or invalid GitHub \($rows) list") else $entries end'
}

latest_ci_attempt() {
  # Do not filter for success: a newer non-passing run must stay visible.
  actions_list "actions/workflows/ci.yaml/runs?event=push&branch=main&head_sha=$commit&per_page=100" workflow_runs |
    jq -r --arg repo "$repo" --arg head "$commit" --arg tree "$tree" '
      def positive_integer: type == "number" and . > 0 and . == floor;
      if any(.[]; (.run_number | positive_integer | not) or (.run_attempt | positive_integer | not)
         or (has("conclusion") | not) or (.conclusion | . != null and type != "string")
         or any(.event, .path, .head_branch, .head_sha, .head_commit.id, .head_commit.tree_id,
                .status, .repository.full_name, .head_repository.full_name; type != "string"))
      then error("invalid GitHub CI run") else . end
      | map(select(.event == "push" and .path == ".github/workflows/ci.yaml" and .head_branch == "main"
                   and .head_sha == $head and .repository.full_name == $repo and .head_repository.full_name == $repo))
      | if (map(.run_number) | unique | length) != length
        then error("ambiguous GitHub CI run") else max_by(.run_number) end
      | select(.head_commit.id == $head and .head_commit.tree_id == $tree
               and .status == "completed" and .conclusion == "success")
      | [.id, .run_attempt] | @tsv'
}

ci_job_passed() {
  local id=$1 attempt=$2
  actions_list "actions/runs/$id/attempts/$attempt/jobs?per_page=100" jobs |
    jq -r --argjson id "$id" --argjson attempt "$attempt" --arg head "$commit" '
      if any(.[]; (has("conclusion") | not) or (.conclusion | . != null and type != "string")
         or (.run_id | type != "number") or (.run_attempt | type != "number")
         or any(.name, .head_sha, .head_branch, .status; type != "string"))
      then error("invalid GitHub CI job") else . end
      | map(select(.name == "ci"))
      | length == 1 and (.[0] | .run_id == $id and .run_attempt == $attempt
          and .head_sha == $head and .head_branch == "main" and .status == "completed" and .conclusion == "success")'
}

accept_tree() {
  printf 'Tree %s passed the full suite at %s.\n' "$tree" "$1" >&2
  printf 'tested=true\nrelease_sha=%s\n' "$commit"
}

if [[ -n $poster ]]; then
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

  train_not_passed=false
  while IFS= read -r head; do
    [[ -n $head ]] || continue
    [[ $head =~ ^[0-9a-f]{40}$ ]] || { echo 'Invalid tested head.' >&2; exit 2; }
    [[ $head != "$commit" ]] || continue
    status=$(full_suite_status "$head")
    case $status in
      passed)
        accept_tree "$head"
        exit 0
        ;;
      not-passed) train_not_passed=true ;;
      missing) ;;
      *) exit 2 ;;
    esac
  done <<< "$candidates"
  if [[ $train_not_passed == true ]]; then
    echo 'A trusted merge-train status for this tree has not passed.' >&2
    echo tested=false
    exit 0
  fi
fi

# A workflow completion event only wakes this check; the receipt comes from the API.
receipt=$(latest_ci_attempt)
if [[ -n $receipt ]]; then
  IFS=$'\t' read -r run_id attempt <<< "$receipt"
  passed=$(ci_job_passed "$run_id" "$attempt")
  if [[ $passed == true ]]; then
    # A rerun may have started while the jobs of the previous attempt were being read.
    current=$(latest_ci_attempt)
    if [[ $receipt == "$current" ]]; then
      accept_tree "$commit (GitHub CI run $run_id, attempt $attempt)"
      exit 0
    fi
  fi
fi

printf 'No passing trusted status or main-push CI receipt found for tree %s.\n' "$tree" >&2
echo tested=false
