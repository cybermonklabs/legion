#!/usr/bin/env bash
# Admit only trees tested by the full CI push job. A merge train's final squash can
# have the same tree as its staging head without having the same commit ID.
set -euo pipefail

if [[ -n ${RELEASE_TREE_CHECK_GH:-} ]]; then
  gh_read() { "$RELEASE_TREE_CHECK_GH" "$@"; }
else
  # shellcheck source=.github/scripts/gh-read.sh
  source "$(dirname "${BASH_SOURCE[0]}")/gh-read.sh"
  gh_read() { gh_wait_reset gh "$@"; }
fi

commit=${COMMIT_SHA:-}
resolve_main=false
if [[ -z $commit ]]; then
  [[ ${GITHUB_REF:-} == refs/heads/main ]] || exit 0
  commit=${GITHUB_SHA:-}
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo '::error::Invalid receiving source SHA.' >&2; exit 2; }
  git fetch --no-tags --depth=1 origin +refs/heads/main:refs/remotes/origin/main
  if [[ $commit != "$(git rev-parse --verify 'refs/remotes/origin/main^{commit}')" ]]; then
    # Main can advance before this check or between attempts. Check the receiving
    # commit in the refreshed history rather than substituting the new tip.
    depth=()
    if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
      depth+=(--unshallow)
    fi
    git fetch --no-tags --filter=tree:0 "${depth[@]}" origin +refs/heads/main:refs/remotes/origin/main
    if ! git merge-base --is-ancestor "$commit" refs/remotes/origin/main; then
      echo "::notice::The release run's source is not in main's history." >&2
      exit 0
    fi
  fi
  tree=$(git rev-parse --verify "$commit^{tree}")
  resolve_main=true
else
  tree=${COMMIT_TREE:-$(git rev-parse --verify "$commit^{tree}")}
fi
[[ $commit =~ ^[0-9a-f]{40}$ && $tree =~ ^[0-9a-f]{40}$ ]] || {
  echo 'Expected a full commit and tree ID.' >&2
  exit 2
}

repo=$GITHUB_REPOSITORY
since=$(date -u -d '3 days ago' +%F)
runs=$(gh_read api --paginate "repos/$repo/actions/workflows/ci.yaml/runs?event=push&status=success&created=%3E%3D$since&per_page=100")
candidates=$(jq -sr --arg repo "$repo" --arg tree "$tree" '
  if length == 0 then error("missing workflow run response") else .[] end
  | .workflow_runs | if type == "array" then .[] else error("invalid workflow run list") end
  | select(.event == "push" and .status == "completed" and .conclusion == "success"
    and .repository.full_name == $repo and .head_repository.full_name == $repo
    and .head_commit.tree_id == $tree
    and (.head_branch == "main" or (.head_branch | strings | startswith("automation/merge-bot/"))))
  | [.id, .run_attempt, .head_sha] | @tsv' <<< "$runs")

while IFS=$'\t' read -r id attempt head; do
  [[ -n $id ]] || continue
  [[ $id =~ ^[1-9][0-9]*$ && $attempt =~ ^[1-9][0-9]*$ && $head =~ ^[0-9a-f]{40}$ ]] || {
    echo 'Invalid CI run ID, attempt or head.' >&2
    exit 2
  }
  # Read only the current attempt from the run listing. An earlier pass cannot
  # cover a failed or skipped retry. The endpoint binds jobs that omit run_attempt.
  jobs=$(gh_read api --paginate "repos/$repo/actions/runs/$id/attempts/$attempt/jobs?per_page=100")
  verdict=$(jq -rs --argjson id "$id" --argjson attempt "$attempt" --arg head "$head" '
    [ (if length == 0 then error("missing workflow job response") else .[] end)
      | .jobs | if type == "array" then .[] else error("invalid workflow job list") end
      | select(.name == "ci") ]
    | length == 1 and (.[0] | .run_id == $id and (.run_attempt == null or .run_attempt == $attempt)
      and .head_sha == $head and .status == "completed" and .conclusion == "success")' <<< "$jobs")
  if [[ $verdict == true ]]; then
    printf 'Tree %s was tested by push run %s (attempt %s).\n' "$tree" "$id" "$attempt" >&2
    echo tested=true
    if [[ $resolve_main == true ]]; then
      printf 'release_sha=%s\n' "$commit"
    fi
    exit 0
  fi
done <<< "$candidates"

printf 'No passing CI push run found for tree %s.\n' "$tree" >&2
echo tested=false
