#!/usr/bin/env bash
# release-tree-check: decides whether a main commit's tree was tested by a passing CI run,
# so that a release is cut only from a tree some CI run passed.
#
# release-tree-tested.yaml runs it for each release workflow (release.yaml,
# release-envoy-listener.yaml, release-envoy-infra.yaml). The jobs that publish packages, push
# images or cut releases skip unless its output is tested=true; legion_build, the worker image's
# build and the listener's image builds still run on an untested tree, and publish nothing. The
# merge bot lands a tested group as one squash commit per pull request on main: the group's last
# commit names the tested tree, the earlier ones do not, and each push to main starts the release
# workflows, so without this check a release could come from an untested prefix tree. A group
# whose staging run failed authorizes no release; its changes ship with the next tested tree,
# since each package's version step takes every change since that package's last tag.
#
# The workflow runs this script on main alone, decided by the bash test
# `[ "$GITHUB_REF" = refs/heads/main ]` in its ref step: an `if:` cannot make it, since GitHub's
# expressions compare text ignoring case and `github.ref == 'refs/heads/main'` also holds on a
# branch named `Main`, which a dispatch can run on (.github/ci-notes/release.md, "Why the ref job,
# and not github.ref, decides main"). Off main the step is skipped and `tested` is empty, so the
# jobs that need tested=true skip and off-main candidate builds proceed.
#
# A tree counts as tested when any of:
#   A. the commit is the head of a merge-group CI run that concluded success, AND the commit
#      carries a ci-ok check run that concluded success: the merge queue landed the commit;
#   B. a CI run whose head's tree equals this commit's tree concluded success and has a
#      passing ci-ok (or ci-ok (dispatch)) check run in its own check suite: a merge-bot
#      staging push (automation/merge-bot/**), a train dispatch (force-march/**) or a
#      bypass dispatch on main tested a tree this commit names. A dispatch counts only on
#      main or on a branch under force-march/, each compared exactly, and only when the
#      inputs its event-fields artifact holds name no job and no two-builds-previous; a
#      dispatch whose inputs cannot be read does not count. Under force-march/ it counts only
#      when ci-route.sh routes it as the train for the account that started each attempt.
# Under A and B, a run with more than one attempt counts only when every test job of its latest
# attempt concluded success.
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
# test job's `if:` holds in every attempt that is not cancelled wherever targets passed, and ci-ok
# fails a failed targets, so a passing ci-ok judged every test job of the train that a cancel did
# not skip. An attempt whose account cannot be read counts the run out. A dispatch of main is
# not read so: there no job's `if:` reads the account, and main-bypass-check.yaml dispatches main
# as github-actions[bot], which is no train account. The branch is compared exactly, as
# ci-route.sh compares it: ci.yaml's conditions ignore case and read a train actor's dispatch of
# Force-March/x as the train too.
#
# Why it reads the test jobs of the latest attempt of a run with more than one: a later attempt
# runs ci-ok again over the jobs it did not re-run, which keep their earlier results, and a cancel
# can leave one of them skipped, since each test job's `if:` holds only while its run is not
# cancelled. The latest attempt's list (actions/runs/<id>/jobs?filter=latest) holds those jobs
# too. The read follows every re-run, whatever an earlier attempt concluded, so it does not rest
# on reading that conclusion. It holds on main as under force-march/, on a merge group, whose
# ci-ok runs on a cancelled attempt too, and on a staging push, though ci-ok's first step fails
# any attempt of one after the first where ci-ok runs: the read rests neither on that step nor on
# ci-ok's judge.
#
# A bypass push to main has no passing run of its tree yet, so its release skips. The bypass
# check (main-bypass-check.yaml) dispatches ci.yaml on main's tip; once that run passes,
# `gh workflow run release.yaml --ref main` releases it. A dispatch of a release workflow on an
# untested tree fails tree_tested, unless its lost_races input marks release-push.sh's restart.
# The next merge-bot group's last commit carries the bypass commit's changes and releases them
# too.
#
# The ci-ok name follows ci.yaml's: plain "ci-ok" for merge-group events, push events (the
# merge bot's staging) and main dispatches; "ci-ok (dispatch)" for the train's dispatches.
# The script reads each matched run's ci-ok from its own check suite.
#
# Inputs (env):
#   COMMIT_SHA              the commit to check (defaults to GITHUB_SHA).
#   GITHUB_REPOSITORY       the repository.
#   COMMIT_TREE             optional: the tree the commit names; computed from git when absent.
#   RELEASE_TREE_CHECK_GH   optional: path to a gh to use instead of gh_wait_reset gh, for
#                           tests that put a stub gh first on PATH.
#
# Output on stdout: tested=true or tested=false (for $GITHUB_OUTPUT).
# Reasoning on stderr.
# Exit 0 on a decision; non-zero only on a bad input or a failed read of runs or check runs.
#
# Its tests are in release-tree-check.test.sh, which sets RELEASE_TREE_CHECK_GH to a stub.
# Run from anywhere:
#   COMMIT_SHA=... COMMIT_TREE=... GITHUB_REPOSITORY=... \
#     .github/scripts/release-tree-check.sh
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

# latest_attempt_miss <run id> <run attempt>: why a run of rule A or B does not count by its
# attempts, or nothing when it does: one attempt, or a latest attempt whose every test job, each
# leg of test-arm64, test-x86_64 and test-browser, concluded success.
latest_attempt_miss() {
  local id=$1 attempts=$2 test_jobs
  if ! [[ $attempts =~ ^[1-9][0-9]{0,3}$ ]]; then
    echo "has no attempt count to read"
  elif [ "$attempts" != 1 ]; then
    if ! test_jobs=$(_gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?filter=latest&per_page=100" \
      --jq '.jobs[] | select(.name | test("^test-(arm64|x86_64|browser)( |$)")) | {name, conclusion}'); then
      echo "has $attempts attempts, and the jobs of its latest attempt could not be read"
    else
      jq -rs --arg attempts "$attempts" '
        if length == 0 then "has \($attempts) attempts, and its latest attempt lists no test job"
        else map(select(.conclusion != "success"))
          | if length == 0 then empty
            else "has \($attempts) attempts, and in its latest attempt \(map("\(.name) concluded \(.conclusion // "nothing yet")") | join(", "))"
            end
        end' <<<"$test_jobs" 2>/dev/null || echo "has $attempts attempts, and the jobs of its latest attempt could not be read"
    fi
  fi
}

COMMIT_SHA=${COMMIT_SHA:-$GITHUB_SHA}
COMMIT_TREE=${COMMIT_TREE:-$(git rev-parse --verify "$COMMIT_SHA^{tree}")}

[[ $COMMIT_SHA =~ ^[0-9a-f]{7,40}$ ]] || { echo "::error::COMMIT_SHA is no commit sha: $COMMIT_SHA" >&2; exit 2; }
[[ $COMMIT_TREE =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || { echo "::error::COMMIT_TREE is no whole tree id: $COMMIT_TREE" >&2; exit 2; }

echo "tree of $COMMIT_SHA is $COMMIT_TREE" >&2

# --- Data fetching ---

# Rule A: merge-group CI runs at this commit, each that concluded success held to its attempts.
mg_listed=$(_gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml \
  --event merge_group --commit "$COMMIT_SHA" --limit 20 \
  --json conclusion,headSha,workflowName,databaseId,attempt)
mg_listed=$(jq -c '.[]' <<<"$mg_listed")
MG_RUNS='[]'
while IFS= read -r mg; do
  [ -n "$mg" ] || continue
  if [ "$(jq -r .conclusion <<<"$mg")" = success ]; then
    why=$(latest_attempt_miss "$(jq -r '.databaseId // ""' <<<"$mg")" "$(jq -r '.attempt // ""' <<<"$mg")")
    if [ -n "$why" ]; then
      echo "merge-group run $(jq -r '.databaseId // "with no id"' <<<"$mg") $why: not counted" >&2
      continue
    fi
  fi
  MG_RUNS=$(jq -c --argjson mg "$mg" '. + [$mg]' <<<"$MG_RUNS")
done <<<"$mg_listed"

# ci-ok check runs at this commit.
COMMIT_CI_OK=$(_gh api \
  "repos/$GITHUB_REPOSITORY/commits/$COMMIT_SHA/check-runs?check_name=ci-ok&filter=all&per_page=100" \
  --jq '[.check_runs[] | {name, conclusion}]')

# Rule B: CI runs whose head's tree matches this commit's tree.
# Search push (merge-bot staging) and dispatch (bypass, train) events from the last 3 days.
since=$(date -u -d '3 days ago' +%F)
tree_runs_rows=$(mktemp)
TREE_RUNS_FILE=$(mktemp)
fields_dir=$(mktemp -d)
trap 'rm -rf "$tree_runs_rows" "$TREE_RUNS_FILE" "$fields_dir"' EXIT
: > "$tree_runs_rows"

for event in push workflow_dispatch; do
  listed=$(_gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=$event&status=success&created=>=$since&per_page=100" \
    --jq ".workflow_runs[] | select(.head_commit.tree_id == \"$COMMIT_TREE\") | {id, event,
      headBranch: .head_branch, headSha: .head_sha, conclusion,
      checkSuiteId: .check_suite_id, runAttempt: .run_attempt}")
  listed=$(jq -c . <<<"$listed")
  while IFS= read -r run; do
    [ -n "$run" ] || continue
    id=$(jq -r .id <<<"$run")
    head=$(jq -r .headSha <<<"$run")
    suite=$(jq -r .checkSuiteId <<<"$run")
    run_event=$(jq -r .event <<<"$run")
    branch=$(jq -r .headBranch <<<"$run")
    if [ "$run_event" != workflow_dispatch ] || [ "$branch" = main ]; then
      ci_ok_name="ci-ok"
    elif [[ $branch == force-march/* ]]; then
      ci_ok_name="ci-ok%20(dispatch)"
    else
      echo "run $id, a dispatch of $branch, is on neither main nor a branch under force-march/: not counted" >&2
      continue
    fi
    if [ "$run_event" = workflow_dispatch ]; then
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
    if [ "$run_event" = workflow_dispatch ] && [ "$branch" != main ]; then
      why=''
      attempts=$(jq -r '.runAttempt // ""' <<<"$run")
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
      if [ -n "$why" ]; then
        echo "run $id on $branch $why: not counted" >&2
        continue
      fi
    fi
    why=$(latest_attempt_miss "$id" "$(jq -r '.runAttempt // ""' <<<"$run")")
    if [ -n "$why" ]; then
      echo "run $id on $branch $why: not counted" >&2
      continue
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
