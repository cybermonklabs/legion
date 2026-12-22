#!/usr/bin/env bash
# A release needs the exact tree of a passing full CI push run. Pull requests,
# schedules and manual dispatches run different test selections.
set -euo pipefail

if [[ -n ${RELEASE_TREE_CHECK_GH:-} ]]; then
  gh_read() { "$RELEASE_TREE_CHECK_GH" "$@"; }
else
  # shellcheck source=.github/scripts/gh-read.sh
  source "$(dirname "${BASH_SOURCE[0]}")/gh-read.sh"
  gh_read() { gh_wait_reset gh "$@"; }
fi

commit=${COMMIT_SHA:-$GITHUB_SHA}
tree=${COMMIT_TREE:-$(git rev-parse --verify "$commit^{tree}")}
[[ $commit =~ ^[0-9a-f]{40}$ && $tree =~ ^[0-9a-f]{40}$ ]] || {
  echo 'Expected a full commit and tree ID.' >&2
  exit 2
}

repo=$GITHUB_REPOSITORY
since=$(date -u -d '3 days ago' +%F)
runs=$(gh_read api --paginate "repos/$repo/actions/workflows/ci.yaml/runs?event=push&status=success&created=%3E%3D$since&per_page=100")
candidates=$(jq -sr --arg repo "$repo" --arg tree "$tree" '
  if length == 0 then error("missing workflow run response") else .[] end
  | .workflow_runs[]
  | select(.event == "push" and .status == "completed" and .conclusion == "success"
    and .head_repository.full_name == $repo and .head_commit.tree_id == $tree
    and (.head_branch == "main" or (.head_branch | startswith("automation/merge-bot/"))))
  | [.id, .run_attempt, .head_sha] | @tsv' <<< "$runs")

while IFS=$'\t' read -r id attempt head; do
  [[ -n $id ]] || continue
  [[ $id =~ ^[1-9][0-9]*$ && $attempt =~ ^[1-9][0-9]*$ && $head =~ ^[0-9a-f]{40}$ ]] || exit 2
  jobs=$(gh_read api --paginate "repos/$repo/actions/runs/$id/attempts/$attempt/jobs?per_page=100")
  verdict=$(jq -rs --arg head "$head" '
    if length == 0 then error("missing workflow job response") else [.[].jobs[] | select(.name == "ci")] end
    | length == 1 and (.[0] | .head_sha == $head and .status == "completed" and .conclusion == "success")' <<< "$jobs")
  if [[ $verdict == true ]]; then
    printf 'Tree %s was tested by push run %s (attempt %s).\n' "$tree" "$id" "$attempt" >&2
    echo tested=true
    exit 0
  fi
done <<< "$candidates"

printf 'No passing CI push run found for tree %s.\n' "$tree" >&2
echo tested=false
