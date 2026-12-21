#!/usr/bin/env bash
# release-tree-check: decides whether a main commit's tree was tested by a passing CI run,
# so that a release is cut only from a tree some CI run passed.
#
# The last squash of a tested merge group can have the staging run's tree; the earlier
# squashes need not. CI evidence must match the tree, not merely contain the commit's changes.
#
# A tree counts as tested when any of:
#   A. the commit is the exact head of a successful merge-group CI run with a passing
#      ci-ok in that run's own check suite;
#   B. a CI run whose head's tree equals this commit's tree concluded success and has a
#      passing ci-ok (or ci-ok (dispatch)) check run in its own check suite: a merge-bot
#      staging push (automation/merge-bot/**), a train dispatch (force-march/**) or a
#      bypass dispatch on main tested a tree this commit names.
#
# The ci-ok name follows ci.yaml's: plain "ci-ok" for merge-group events, push events (the
# merge bot's staging) and main dispatches; "ci-ok (dispatch)" only for off-main
# workflow_dispatch (trains on force-march/**). The script reads each matched run's ci-ok
# from its own check suite.
#
# Inputs (env):
#   COMMIT_SHA              optional: check CI evidence for a specific commit (test harness).
#   GITHUB_REPOSITORY       the repository.
#   COMMIT_TREE             optional: the tree the commit names; computed from git when absent.
#   RELEASE_TREE_CHECK_GH   optional: path to a gh to use instead of gh_wait_reset gh, for
#                           tests that put a stub gh first on PATH.
#
# Output: tested=true or tested=false, and release_sha only for a tested receiving source
# that the fetched main history contains.
# Exit 0 on a decision; non-zero only on a bad input or a failed read.
#
# Its tests are in release-tree-check.test.sh, which sets RELEASE_TREE_CHECK_GH to a stub.
# With no explicit commit, run from a trusted repository checkout whose origin is GitHub:
# an attestation cannot sign a different source commit than GITHUB_SHA.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# _gh: the one way this script calls gh. In production, gh_wait_reset waits out a spent API
# budget within JOB_TIMEOUT_MINUTES. In tests, RELEASE_TREE_CHECK_GH names a stub gh.
if [ -n "${RELEASE_TREE_CHECK_GH:-}" ]; then
  _gh() { "$RELEASE_TREE_CHECK_GH" "$@"; }
else
  # shellcheck source=.github/scripts/gh-read.sh
  source "$script_dir/gh-read.sh"
  _gh() { gh_wait_reset gh "$@"; }
fi

resolve_main=false
if [[ -z ${COMMIT_SHA:-} ]]; then
  [[ ${GITHUB_REF:-} == refs/heads/main ]] || exit 0
  [[ $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]] || { echo "::error::Invalid receiving source SHA." >&2; exit 2; }
  git fetch --no-tags --depth=1 origin +refs/heads/main:refs/remotes/origin/main
  if [[ "$GITHUB_SHA" != "$(git rev-parse --verify 'refs/remotes/origin/main^{commit}')" ]]; then
    # A later untested push must not discard a tested snapshot already waiting to release.
    depth=()
    if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
      depth+=(--unshallow)
    fi
    git fetch --no-tags --filter=tree:0 "${depth[@]}" origin +refs/heads/main:refs/remotes/origin/main
    if ! git merge-base --is-ancestor "$GITHUB_SHA" refs/remotes/origin/main; then
      echo "::notice::The release run's source is not in main's history." >&2
      exit 0
    fi
  fi
  COMMIT_SHA=$GITHUB_SHA
  COMMIT_TREE=$(git rev-parse --verify "$COMMIT_SHA^{tree}")
  resolve_main=true
fi
COMMIT_TREE=${COMMIT_TREE:-$(git rev-parse --verify "$COMMIT_SHA^{tree}")}

[[ $COMMIT_SHA =~ ^[0-9a-f]{7,40}$ ]] || { echo "::error::COMMIT_SHA is no commit sha: $COMMIT_SHA" >&2; exit 2; }
[[ $COMMIT_TREE =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || { echo "::error::COMMIT_TREE is no whole tree id: $COMMIT_TREE" >&2; exit 2; }

echo "tree of $COMMIT_SHA is $COMMIT_TREE" >&2

# The workflow-scoped endpoint identifies CI. Bind its merge-group runs to the exact head
# SHA, and its recent staging and dispatch runs to the tested tree.
since=$(date -u -d '3 days ago' +%F)
tested=false
for event in merge_group push workflow_dispatch; do
  if [[ "$event" == merge_group ]]; then
    query="head_sha=$COMMIT_SHA"
    match=".head_sha == \"$COMMIT_SHA\""
  else
    query="created=>=$since"
    match=".head_commit.tree_id == \"$COMMIT_TREE\""
  fi
  listed=$(_gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=$event&status=success&$query&per_page=100" \
    --jq ".workflow_runs[] | select(.event == \"$event\" and .conclusion == \"success\" and $match) |
      {id, headBranch: .head_branch, headSha: .head_sha, checkSuiteId: .check_suite_id}")
  listed=$(jq -c . <<<"$listed")
  while IFS= read -r run; do
    [ -n "$run" ] || continue
    head=$(jq -r .headSha <<<"$run")
    suite=$(jq -r .checkSuiteId <<<"$run")
    branch=$(jq -r .headBranch <<<"$run")
    [[ "$suite" =~ ^[1-9][0-9]*$ ]] || continue
    if [[ "$event" == workflow_dispatch && "$branch" != main ]]; then
      ci_ok_name="ci-ok (dispatch)"
    else
      ci_ok_name="ci-ok"
    fi
    ci_ok=$(_gh api --paginate \
      "repos/$GITHUB_REPOSITORY/commits/$head/check-runs?check_name=${ci_ok_name// /%20}&filter=all&per_page=100" \
      --jq ".check_runs[] | select(.check_suite.id == $suite and .name == \"$ci_ok_name\" and .conclusion == \"success\") | true")
    if [[ -n "$ci_ok" ]]; then
      tested=true
      printf 'tested by %s CI run %s on %s\n' "$event" "$(jq -r .id <<<"$run")" "$branch" >&2
      break 2
    fi
  done <<<"$listed"
done

[[ "$tested" == true ]] || echo "not tested" >&2
printf 'tested=%s\n' "$tested"
if [[ $resolve_main == true && $tested == true ]]; then
  printf 'release_sha=%s\n' "$COMMIT_SHA"
fi
