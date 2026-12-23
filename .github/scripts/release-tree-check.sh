#!/usr/bin/env bash
# release-tree-check: decides whether a main commit's tree was tested by a passing CI run,
# so that a release is cut only from a tree some CI run passed.
#
# Staging and dispatch runs are matched by tree, not commit, because a tested group lands on main
# as new squash commits, not as the commit its run tested.
# A single Train-Run claim can qualify through its named run's tested tree.
# If it does not, or the claim is split or invalid, only passing full main CI
# on the receiving commit itself can qualify it.
#
# A dispatch's inputs are read from its event-fields artifact because no field the runs API serves
# records its route. A named job, release comparison or deep formal-models
# comparison can show a passing check without running the full suite.
#
# Under force-march/ the account of every attempt is read because each test job's `if:` and
# ci-ok's read the account that started their attempt, so another account's re-run can skip a
# failed leg that a later train attempt's ci-ok passes over; no job's `if:` reads it on main.
# For any rerun the latest jobs must also account for successful test legs.
#
# The branch is compared exactly because ci.yaml's conditions ignore case and would read
# Force-March/x as the train.
#
# A run with more than one attempt counts only when every test job of its latest attempt
# concluded success, because a later attempt runs ci-ok again over the jobs it did not re-run,
# which keep their earlier results, and a cancel can leave one of them skipped: each test job's
# `if:` holds only while its run is not cancelled. The latest attempt's list
# (actions/runs/<id>/jobs?filter=latest) holds those jobs too. It is read after any re-run, of
# every event, so it rests neither on an earlier attempt's conclusion nor on ci-ok's judge.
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

train_landing_claim() {
  git show -s --format=%B "$1" |
    GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null git -C / interpret-trailers --parse --no-divider |
    jq -nRr '
      [inputs] as $trailers |
      [$trailers[] | select(test("^Train-Run:"; "i"))] as $runs |
      [$trailers[] | select(test("^Train-Member:"; "i"))] as $members |
      if ($runs + $members | length) == 0 then "none"
      elif ($runs | length) == 1 and ($members | length) == 1 and
        ($members[0] | test("^Train-Member: #[1-9][0-9]* [0-9a-f]{40}$")) then
        ($runs[0] | capture("^Train-Run: (?<id>[1-9][0-9]*)$").id) // "direct"
      else "direct" end'
}

# latest_attempt_miss <run id> <run attempt>: prints why a run does not count by its attempts, or
# nothing when it has one attempt or its latest attempt passed every test job.
latest_attempt_miss() {
  local id=$1 attempts=$2 jobs job class route
  local -a test_jobs=()
  if ! [[ $attempts =~ ^[1-9][0-9]{0,3}$ ]]; then
    echo "has no attempt count to read"
  elif [ "$attempts" != 1 ]; then
    if ! jobs=$(_gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?filter=latest&per_page=100" \
      --jq '.jobs[] | {name, conclusion}') ||
      ! jobs=$(jq -c '{name, conclusion, class: (.name | sub(" \\(.*\\)$"; ""))}' <<<"$jobs" 2>/dev/null); then
      echo "has $attempts attempts, and the jobs of its latest attempt could not be read"
    else
      while IFS= read -r job; do
        [[ -n "$job" ]] || continue
        class=$(jq -r .class <<<"$job")
        route=$(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/release-tree-check \
          GITHUB_TRIGGERING_ACTOR='' CI_JOB="$class" TWO_BUILDS_PREVIOUS='' \
          "$script_dir/ci-route.sh" 2>/dev/null) || route=''
        if [[ "$route" == named ]]; then
          test_jobs+=("$job")
        fi
      done <<<"$jobs"
      jq -rs --arg attempts "$attempts" '
        if length == 0 then "has \($attempts) attempts, and its latest attempt lists no test job"
        else map(select(.conclusion != "success"))
          | if length == 0 then empty
            else "has \($attempts) attempts, and in its latest attempt \(map("\(.name) concluded \(.conclusion // "nothing yet")") | join(", "))"
            end
        end' < <(printf '%s\n' "${test_jobs[@]}") 2>/dev/null || echo "has $attempts attempts, and the jobs of its latest attempt could not be read"
    fi
  fi
}

resolve_main=false
if [[ -z ${COMMIT_SHA:-} ]]; then
  [[ ${GITHUB_REF:-} == refs/heads/main ]] || exit 0
  [[ $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]] || { echo "::error::Invalid receiving source SHA." >&2; exit 2; }
  git fetch --no-tags --depth=1 origin +refs/heads/main:refs/remotes/origin/main
  if [[ "$GITHUB_SHA" != "$(git rev-parse --verify 'refs/remotes/origin/main^{commit}')" ]]; then
    # A source behind main's tip is still checked when main's history holds it: main can move
    # after a run starts and before this check reads it, and an operator's rerun of a tested
    # arrival that a newer arrival replaced keeps that arrival's commit.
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
claim=none
if [[ $resolve_main == true ]]; then
  claim=$(train_landing_claim "$COMMIT_SHA")
fi

# The workflow-scoped endpoint identifies CI.
since=$(date -u -d '3 days ago' +%F)
tested=false
fields_dir=$(mktemp -d)
trap 'rm -rf "$fields_dir"' EXIT
case $claim in
  none) sources=(merge_group push workflow_dispatch) ;;
  direct) sources=(workflow_dispatch) ;;
  *) sources=(named workflow_dispatch) ;;
esac
run_fields='{id, headBranch: .head_branch, headSha: .head_sha,
  checkSuiteId: .check_suite_id, runAttempt: .run_attempt}'
for source in "${sources[@]}"; do
  event=$source
  if [[ "$source" == named ]]; then
    if named_run=$(_gh api "repos/$GITHUB_REPOSITORY/actions/runs/$claim" 2>"$fields_dir/named-run.err"); then
      cat "$fields_dir/named-run.err" >&2
    else
      lookup_status=$?
      cat "$fields_dir/named-run.err" >&2
      [[ $(<"$fields_dir/named-run.err") == *"(HTTP 404)"* ]] || exit "$lookup_status"
      continue
    fi
    event=$(jq -r --arg id "$claim" --arg tree "$COMMIT_TREE" '
      select((.id | tostring) == $id and .path == ".github/workflows/ci.yaml" and
        .status == "completed" and .conclusion == "success" and
        .head_commit.tree_id == $tree and
        ((.event == "push" and ((.head_branch // "") | startswith("automation/merge-bot/"))) or
         (.event == "workflow_dispatch" and ((.head_branch // "") | startswith("force-march/"))))) |
      .event' <<<"$named_run")
    if [[ -z "$event" ]]; then
      printf 'named CI run %s is not a successful group run on this tree\n' "$claim" >&2
      continue
    fi
    listed=$(jq -c "$run_fields" <<<"$named_run")
  else
    if [[ "$claim" != none ]]; then
      # A split or invalid claim must not borrow another branch or commit's run.
      query="head_sha=$COMMIT_SHA"
      match=".head_branch == \"main\" and .head_sha == \"$COMMIT_SHA\" and .head_commit.tree_id == \"$COMMIT_TREE\""
    elif [[ "$event" == merge_group ]]; then
      query="head_sha=$COMMIT_SHA"
      match=".head_sha == \"$COMMIT_SHA\""
    else
      query="created=>=$since"
      match=".head_commit.tree_id == \"$COMMIT_TREE\""
    fi
    listed=$(_gh api --paginate \
      "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=$event&status=success&$query&per_page=100" \
      --jq ".workflow_runs[] | select(.event == \"$event\" and .conclusion == \"success\" and $match) | $run_fields")
    listed=$(jq -c . <<<"$listed")
  fi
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
        elif (.["formal-models-deep"] // "false" | tostring) != "false" then
          "was dispatched with formal-models-deep, which runs formal models alone"
        else empty end' <<<"${inputs:-null}")
      if [ -n "$why" ]; then
        echo "run $id on $branch $why: not counted" >&2
        continue
      fi
    fi
    why=''
    attempts=$(jq -r '.runAttempt // ""' <<<"$run")
    if [[ "$event" == workflow_dispatch && "$branch" != main ]]; then
      if [[ $attempts =~ ^[1-9][0-9]{0,3}$ ]]; then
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
    fi
    if [ -n "$why" ]; then
      echo "run $id on $branch $why: not counted" >&2
      continue
    fi
    why=$(latest_attempt_miss "$id" "$attempts")
    if [ -n "$why" ]; then
      echo "run $id on $branch $why: not counted" >&2
      continue
    fi
    ci_ok=$(_gh api --paginate \
      "repos/$GITHUB_REPOSITORY/commits/$head/check-runs?check_name=${ci_ok_name// /%20}&filter=all&per_page=100" \
      --jq ".check_runs[] | select(.check_suite.id == $suite and .name == \"$ci_ok_name\" and .conclusion == \"success\") | true")
    if [[ -n "$ci_ok" ]]; then
      tested=true
      printf 'tested by %s CI run %s on %s\n' "$event" "$id" "$branch" >&2
      break 2
    fi
  done <<<"$listed"
done

[[ "$tested" == true ]] || echo "not tested" >&2
printf 'tested=%s\n' "$tested"
if [[ $resolve_main == true && $tested == true ]]; then
  printf 'release_sha=%s\n' "$COMMIT_SHA"
fi
