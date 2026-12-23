#!/usr/bin/env bash
# Release only a main tree with an immutable, independently verified full-suite receipt.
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
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo '::error::Invalid receiving source SHA.' >&2; exit 2; }
origin_file="$(git rev-parse --show-toplevel)/.github/release-receipt-origin"
if [[ ! -f $origin_file || -L $origin_file ]]; then
  echo '::error::The protected release receipt origin file is missing.' >&2
  exit 2
fi
origin=$(<"$origin_file")
[[ $origin =~ ^https://[a-zA-Z0-9.-]+(:[0-9]+)?$ ]] || {
  echo '::error::The protected release receipt origin is not enrolled as an HTTPS origin.' >&2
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

full_suite_passed() {
  local route=$1 sha=$2 response body code
  response=$(curl --disable --silent --show-error --proto '=https' --max-redirs 0 \
    --connect-timeout 5 --max-time 15 --max-filesize 65536 --write-out '\n%{http_code}' \
    "$origin/v1/$repo/commits/$route/$sha.json") || return 1
  code=${response##*$'\n'}
  body=${response%$'\n'*}
  case "$code" in
    404) echo false; return ;;
    200) ;;
    *) echo "::error::Full-suite receipt endpoint returned HTTP $code." >&2; return 1 ;;
  esac
  if ! jq -es --arg repo "$repo" --arg route "$route" --arg sha "$sha" --arg tree "$tree" '
    def natural: type == "number" and . >= 0 and floor == .;
    def identifier: type == "string" and length > 0;
    def commit_sha: type == "string" and test("^[a-f0-9]{40}$");
    def timestamp:
      if type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]+)?Z$")
      then sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601
      else error("invalid receipt timestamp") end;
    length == 1 and (.[0] |
      .schema == "legion/full-suite-receipt/v1" and .repository == $repo and
      .protected_ref == "refs/heads/main" and .tested_sha == $sha and .tested_tree == $tree and
      (if $route == "main" then .tested_ref == "refs/heads/main"
       else (.tested_ref | type == "string" and test("^refs/heads/automation/merge-bot/.+")) end) and
      (.base_sha | commit_sha) and .verdict == "success" and
      (.source_event_at | timestamp) <= (.attempt.started_at | timestamp) and
      (.attempt.started_at | timestamp) <= (.attempt.completed_at | timestamp) and
      (.attempt |
        (.number | natural and . > 0) and (.job_uid | identifier) and
        (.invocations.compiler | identifier) and (.invocations.full_suite | identifier) and
        (.targets |
          ([.required, .passed, .failed, .missing, .uncached_local, .uncached_remote] | all(natural)) and
          .required > 0 and .passed == .required and .failed == 0 and .missing == 0 and
          .uncached_local + .uncached_remote <= .passed))
    )' <<< "$body" > /dev/null; then
    echo '::error::Full-suite receipt does not prove a successful suite on the exact tree.' >&2
    return 1
  fi
  echo true
}

accept_tree() {
  printf 'Tree %s passed the full suite at %s.\n' "$tree" "$1" >&2
  printf 'tested=true\nrelease_sha=%s\n' "$commit"
}

passed=$(full_suite_passed main "$commit")
if [[ $passed == true ]]; then
  accept_tree "$commit"
  exit 0
fi

# Ask only for commit and tree IDs. Read group receipts only for matching trees.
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
  passed=$(full_suite_passed groups "$head")
  if [[ $passed == true ]]; then
    accept_tree "$head"
    exit 0
  fi
done <<< "$candidates"

printf 'No passing full-suite receipt found for tree %s.\n' "$tree" >&2
echo tested=false
