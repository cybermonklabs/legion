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
#      bypass dispatch on main tested a tree this commit names. A dispatch counts only on
#      main or on a branch under force-march/, each compared exactly, and only when the
#      inputs its event-fields artifact holds name no job and no two-builds-previous; a
#      dispatch whose inputs cannot be read does not count. Under force-march/ it counts only
#      when ci-route.sh routes it as the train for the account that started each attempt.
#
# Why rule B reads a dispatch's inputs: no field of the run that the runs API serves records its
# route, and a dispatch that names a job or two-builds-previous tests one class of tests or the
# release comparison alone. A passing ci-ok does not show that it named neither: ci-route.sh
# reads the actor of the attempt that runs targets, ci-ok's `if:` the actor of the attempt that
# runs ci-ok, and a re-run of some jobs runs ci-ok again without targets. A train actor's dispatch
# of force-march/x that names a job is refused; another actor's re-run of it takes the named route
# and skips ci-ok; the train actor's re-run of the named job then runs ci-ok over the named route's
# jobs, and it passes. The inputs are the same in every attempt. ci.yaml's targets job keeps them
# in the run's event-fields artifact for 90 days, written after its route step and its history
# fetch passed, so a run refused there has none; main-bypass-check.sh's rule B reads them there
# too.
#
# Why it reads the account of every attempt under force-march/: there each test job's `if:` and
# ci-ok's read the account that started their attempt, and ci-ok-judge.sh passes a skipped test
# job. A train account's attempt 1 fails a test-arm64 leg; another account's re-run of the failed
# jobs skips test-arm64 and ci-ok; the train account's re-run of one test-x86_64 leg runs ci-ok
# again, which passes over the skipped test-arm64. When ci-route.sh routes the dispatch, with both
# inputs empty, as the train for every attempt's account (actions/runs/<id>/attempts/<n>), each
# test job's `if:` holds in every attempt wherever targets passed, and ci-ok fails a failed
# targets, so a passing ci-ok judged every test job of the train. An attempt whose account cannot
# be read counts the run out. A dispatch of main is not read so: there no job's `if:` reads the
# account, and main-bypass-check.yaml dispatches main as github-actions[bot], which is no train
# account. The branch is compared exactly, as ci-route.sh compares it: ci.yaml's conditions
# ignore case and read a train actor's dispatch of Force-March/x as the train too.
#
# A bypass push to main has no passing run of its tree yet, so its own release run releases
# nothing. The bypass check (main-bypass-check.yaml) dispatches ci.yaml on main's tip; once that
# run passes, `gh workflow run release.yaml --ref main` releases main's tip when its tree is the
# one that run tested. release-tree-tested.yaml fails a manual dispatch whose tree no passing run
# tested, and ends a dispatch that relays a CI run (ci_run_id) whose receiving tree is untested
# without a release. The next merge-bot group's last commit carries the bypass commit's changes and
# releases them too.
#
# Inputs (env):
#   COMMIT_SHA              optional: check CI evidence for a specific commit (test harness).
#   GITHUB_REPOSITORY       the repository.
#   COMMIT_TREE             optional: the tree the commit names; computed from git when absent.
#   RELEASE_TREE_CHECK_GH   optional: path to a gh to use instead of gh_wait_reset gh, for
#                           tests that put a stub gh first on PATH.
#
# Output: tested=true or tested=false, and release_sha only for a tested receiving source
# (GITHUB_SHA) that main's fetched history contains. With no COMMIT_SHA it prints nothing and
# exits 0 off main, and when main's history does not hold GITHUB_SHA.
# Exit 0 on a decision; non-zero only on a bad input, a failed fetch of main or a failed read
# of runs or check runs.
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
    # A source behind main's tip is still checked when main's history holds it: an operator's
    # rerun of a tested arrival that a newer arrival replaced in the queue keeps that arrival's commit.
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
fields_dir=$(mktemp -d)
trap 'rm -rf "$fields_dir"' EXIT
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
      {id, headBranch: .head_branch, headSha: .head_sha, checkSuiteId: .check_suite_id,
       runAttempt: .run_attempt}")
  listed=$(jq -c . <<<"$listed")
  while IFS= read -r run; do
    [ -n "$run" ] || continue
    id=$(jq -r .id <<<"$run")
    head=$(jq -r .headSha <<<"$run")
    suite=$(jq -r .checkSuiteId <<<"$run")
    branch=$(jq -r .headBranch <<<"$run")
    [[ "$suite" =~ ^[1-9][0-9]*$ ]] || continue
    if [[ "$event" != workflow_dispatch || "$branch" == main ]]; then
      ci_ok_name="ci-ok"
    elif [[ $branch == force-march/* ]]; then
      ci_ok_name="ci-ok (dispatch)"
    else
      echo "run $id, a dispatch of $branch, is on neither main nor a branch under force-march/: not counted" >&2
      continue
    fi
    if [[ "$event" == workflow_dispatch ]]; then
      inputs=''
      if _gh run download "$id" --repo "$GITHUB_REPOSITORY" -n event-fields -D "$fields_dir/$id" </dev/null >/dev/null; then
        inputs=$(jq -c '.inputs | objects' "$fields_dir/$id/event-fields.json" 2>/dev/null) || inputs=''
      fi
      why=$(jq -r 'if . == null then "has no dispatch inputs to read from an event-fields artifact"
        elif (.job // "") != "" then "was dispatched with job \(.job), which runs one job alone"
        elif (.["two-builds-previous"] // "") != "" then
          "was dispatched with two-builds-previous \(.["two-builds-previous"]), which runs the release comparison alone"
        else empty end' <<<"${inputs:-null}")
      if [ -n "$why" ]; then
        echo "run $id on $branch $why: not counted" >&2
        continue
      fi
    fi
    if [[ "$event" == workflow_dispatch && "$branch" != main ]]; then
      why=''
      attempts=$(jq -r '.runAttempt // ""' <<<"$run")
      if [[ $attempts =~ ^[1-9][0-9]*$ ]]; then
        for ((n = 1; n <= attempts; n++)); do
          account=$(_gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/attempts/$n" \
            --jq '.triggering_actor.login // ""') || account=''
          if [ -z "$account" ]; then
            why="has attempt $n, whose account could not be read"
            break
          fi
          # ci-route.sh's refusal is an ::error:: line, which would annotate this job: drop it.
          route=$(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF="refs/heads/$branch" \
            GITHUB_TRIGGERING_ACTOR="$account" CI_JOB='' TWO_BUILDS_PREVIOUS='' \
            "$script_dir/ci-route.sh" 2>/dev/null) || route=''
          if [ "$route" != group ]; then
            why="has attempt $n, started by $account, for whom ci-route.sh does not route it as the train"
            break
          fi
        done
      else
        why="has no attempt count to read"
      fi
      if [ -n "$why" ]; then
        echo "run $id on $branch $why: not counted" >&2
        continue
      fi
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
