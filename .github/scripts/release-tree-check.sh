#!/usr/bin/env bash
# release-tree-check: decides whether a main commit's tree was tested by a passing CI run,
# so that a release is cut only from a tree some CI run passed.
#
# The last squash of a tested merge group can have the staging run's tree; the earlier
# squashes need not. CI evidence must match the tree, not merely contain the commit's changes.
#
# A tree counts as tested when any of:
#   A. the commit is the head of a merge-group CI run that concluded success, AND the commit
#      carries a ci-ok check run that concluded success: the merge queue landed the commit;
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
#   COMMIT_SHA              optional: check this specific commit instead of resolving main.
#   GITHUB_REPOSITORY       the repository.
#   COMMIT_TREE             optional: the tree the commit names; computed from git when absent.
#   RELEASE_TREE_CHECK_GH   optional: path to a gh to use instead of gh_wait_reset gh, for
#                           tests that put a stub gh first on PATH.
#
# Output: tested=true or tested=false, and release_sha for an independently tested main tip.
# Publication must separately compare that tip to the run's source claim.
# Exit 0 on a decision; non-zero only on a bad input or a failed read.
#
# Its tests are in release-tree-check.test.sh, which sets RELEASE_TREE_CHECK_GH to a stub.
# With no explicit commit, run from a trusted repository checkout whose origin is GitHub.
# --source checks the receiving workflow's source snapshot instead, after proving it remains
# on main. The immutable source claims in its attestations cannot be retargeted to a newer tip.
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
  git fetch --no-tags --depth=1 origin +refs/heads/main:refs/remotes/origin/main
  COMMIT_SHA=$(git rev-parse --verify 'refs/remotes/origin/main^{commit}')
  if [[ ${1:-} == --source && $COMMIT_SHA != "$GITHUB_SHA" ]]; then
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
    COMMIT_SHA=$GITHUB_SHA
  fi
  COMMIT_TREE=$(git rev-parse --verify "$COMMIT_SHA^{tree}")
  resolve_main=true
fi
COMMIT_TREE=${COMMIT_TREE:-$(git rev-parse --verify "$COMMIT_SHA^{tree}")}

[[ $COMMIT_SHA =~ ^[0-9a-f]{7,40}$ ]] || { echo "::error::COMMIT_SHA is no commit sha: $COMMIT_SHA" >&2; exit 2; }
[[ $COMMIT_TREE =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || { echo "::error::COMMIT_TREE is no whole tree id: $COMMIT_TREE" >&2; exit 2; }

echo "tree of $COMMIT_SHA is $COMMIT_TREE" >&2

# --- Data fetching ---

# Rule A: merge-group CI runs at this commit.
MG_RUNS=$(_gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml \
  --event merge_group --commit "$COMMIT_SHA" --limit 20 \
  --json conclusion,headSha,workflowName)

# ci-ok check runs at this commit.
COMMIT_CI_OK=$(_gh api \
  "repos/$GITHUB_REPOSITORY/commits/$COMMIT_SHA/check-runs?check_name=ci-ok&filter=all&per_page=100" \
  --jq '[.check_runs[] | {name, conclusion}]')

# Rule B: CI runs whose head's tree matches this commit's tree.
# Search push (merge-bot staging) and dispatch (bypass, train) events from the last 3 days.
since=$(date -u -d '3 days ago' +%F)
tree_runs_rows=$(mktemp)
TREE_RUNS_FILE=$(mktemp)
trap 'rm -f "$tree_runs_rows" "$TREE_RUNS_FILE"' EXIT
: > "$tree_runs_rows"

for event in push workflow_dispatch; do
  listed=$(_gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=$event&status=success&created=>=$since&per_page=100" \
    --jq ".workflow_runs[] | select(.head_commit.tree_id == \"$COMMIT_TREE\") | {id, event,
      headBranch: .head_branch, headSha: .head_sha, conclusion,
      checkSuiteId: .check_suite_id}")
  listed=$(jq -c . <<<"$listed")
  while IFS= read -r run; do
    [ -n "$run" ] || continue
    head=$(jq -r .headSha <<<"$run")
    suite=$(jq -r .checkSuiteId <<<"$run")
    run_event=$(jq -r .event <<<"$run")
    branch=$(jq -r .headBranch <<<"$run")
    # ci-ok (dispatch) only for off-main workflow_dispatch; push events and main dispatches
    # use the plain ci-ok name, as ci.yaml's ci-ok job does (ci.yaml:975).
    if [ "$run_event" = workflow_dispatch ] && [ "$branch" != main ]; then
      ci_ok_name="ci-ok%20(dispatch)"
    else
      ci_ok_name="ci-ok"
    fi
    ci_ok=$(_gh api \
      "repos/$GITHUB_REPOSITORY/commits/$head/check-runs?check_name=$ci_ok_name&filter=all&per_page=100" \
      --jq "[.check_runs[] | select(.check_suite.id == $suite) | {name, conclusion}]")
    jq -nc --argjson run "$run" --argjson ci_ok "$ci_ok" \
      '$run + {ciOk: $ci_ok} | del(.checkSuiteId)' >> "$tree_runs_rows"
  done <<<"$listed"
done

jq -s '.' "$tree_runs_rows" > "$TREE_RUNS_FILE"

# --- Decision ---

read -r -d '' program <<'JQ' || true
def ci_ok_passed: any(.[]; .conclusion == "success");

# Rule A: merge-group run at this commit with passing ci-ok.
($mg_runs | [.[] | select(.headSha == $sha and .conclusion == "success")]) as $mg_pass |

# Rule B: tree-matching run with passing ci-ok.
($tree_runs[0] | [.[] | select(.conclusion == "success" and (.ciOk | ci_ok_passed))]) as $tree_pass |

($mg_pass | length) as $mg_pass_count |
($tree_pass | length) as $tree_pass_count |

if ($mg_pass_count > 0) and ($ci_ok | ci_ok_passed) then
  "tested by merge queue" | . as $reason | {reason: $reason, verdict: "tested=true"}
elif $tree_pass_count > 0 then
  ($tree_pass[0]) as $run |
  "tested by \($run.event) CI run \($run.id) on \($run.headBranch)" |
  . as $reason | {reason: $reason, verdict: "tested=true"}
else
  "not tested" | . as $reason | {reason: $reason, verdict: "tested=false"}
end
JQ

result=$(jq -rn \
  --arg sha "$COMMIT_SHA" --arg tree "$COMMIT_TREE" \
  --argjson mg_runs "$MG_RUNS" --argjson ci_ok "$COMMIT_CI_OK" \
  --slurpfile tree_runs "$TREE_RUNS_FILE" \
  "$program")

reason=$(jq -r '.reason' <<<"$result")
verdict=$(jq -r '.verdict' <<<"$result")

echo "$reason" >&2
echo "$verdict"
if [[ $resolve_main == true && $verdict == tested=true ]]; then
  printf 'release_sha=%s\n' "$COMMIT_SHA"
fi
