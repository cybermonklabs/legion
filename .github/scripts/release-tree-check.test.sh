#!/usr/bin/env bash
# Tests for `release-tree-check.sh`: whether a main commit's tree was tested by a passing CI run,
# so that a release is cut only from a tree some CI run passed.
#
# release-tree-check.sh fetches data from GitHub through gh and makes the decision. Each case
# sets RELEASE_TREE_CHECK_GH to a stub gh that returns fixture data, sets COMMIT_SHA, COMMIT_TREE
# and GITHUB_REPOSITORY, and runs the script. The stub handles `gh api` with
# their --jq flag, keying fixtures on the URL, so the script's own jq filters (including the
# tree_id select) run against the fixture data and produce the right answer for each tree.
# The admission cases also run in a real checkout, with the event SHA, staging head,
# checked-out revision and current origin/main represented separately.
#
# Run from anywhere: .github/scripts/release-tree-check.test.sh
# CI runs it as //.github/scripts:release_tree_check_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
if [[ ${RELEASE_TREE_CHECK_KEEP_FIXTURES:-} == 1 ]]; then
  printf 'Release tree check fixtures: %s\n' "$work"
else
  trap 'rm -rf "$work"' EXIT
fi

# --- Fixture data ---
# A merge-bot group: the last commit has the tested tree; earlier ones do not.
prefix_sha=9f00e1a60a430000000000000000000000000000
prefix_tree=f56c713529000000000000000000000000000000
tested_sha=901d96f939910000000000000000000000000000
tested_tree=5eee376cb0fa0000000000000000000000000000

# A queue-landed commit.
queued_sha=6666666666666666666666666666666666666666
queued_tree=ffffffffffffffffffffffffffffffffffffffff

# The staging push CI run that tested the group's tree.
staging_run_id=50696953315
staging_head=8888888888888888888888888888888888888888
staging_suite=136987866029
staging_branch="automation/merge-bot/abc/1"

# A train dispatch run on force-march.
train_run_id=49311924628
train_head=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
train_suite=888888888
train_branch="force-march/gM77"

repo="cybermonklabs/legion"

# --- Stub gh ---
# The stub returns fixture data from STUB_* env vars, keyed by URL for gh api calls.
# It applies --jq filters by piping fixture data through real jq, so the script's own
# select(.head_commit.tree_id == ...) runs against the fixture and chooses the right answer.
# STUB_CHECK_RUNS_<sha> variables provide per-commit check-run responses.
# STUB_EVENT_FIELDS_<run id> holds the event-fields.json of that run's event-fields artifact;
# `gh run download` of a run with none, or of another artifact name, fails as gh does.
# STUB_ATTEMPT_<run id>_<n> holds attempt n of that run as the attempts API serves it, the account
# that started it and its conclusion; a read of an attempt with none fails, as GitHub's 404 does.
# STUB_JOBS_<run id> holds that run's jobs as `actions/runs/<id>/jobs?filter=latest` serves them,
# or `raw:<text>`, which the stub prints as gh would print an answer that is no JSON; a read of a
# run with none, or without filter=latest, fails.
stub_dir="$work/stub"
mkdir -p "$stub_dir"
cat > "$stub_dir/gh" << 'STUB'
#!/usr/bin/env bash
set -euo pipefail
a=("$@")

# Parse --jq filter.
jf=""
i=0
while [ $i -lt ${#a[@]} ]; do
  [ "${a[$i]}" = "--jq" ] && { jf="${a[$((i+1))]}"; break; }
  i=$((i+1))
done

d=""
if [ "${a[0]} ${a[1]:-}" = "run download" ]; then
  var="STUB_EVENT_FIELDS_${a[2]}"
  name="" dir=""
  i=3
  while [ $i -lt ${#a[@]} ]; do
    case "${a[$i]}" in
      -n) name="${a[$((i+1))]}" ;;
      -D) dir="${a[$((i+1))]}" ;;
    esac
    i=$((i+1))
  done
  if [ "$name" != event-fields ] || [ -z "${!var:-}" ] || [ -z "$dir" ]; then
    echo "no valid artifacts found to download" >&2
    exit 1
  fi
  mkdir -p "$dir"
  printf '%s\n' "${!var}" > "$dir/event-fields.json"
  exit 0
elif [ "${a[0]}" = api ]; then
  # Find URL: first positional after "api", skipping flag+value pairs.
  url=""
  i=1
  while [ $i -lt ${#a[@]} ]; do
    case "${a[$i]}" in
      --jq|-H) i=$((i+2)); continue ;;
      --paginate) i=$((i+1)); continue ;;
      -*) i=$((i+1)); continue ;;
      *) url="${a[$i]}"; break ;;
    esac
  done

  if [[ "$url" == *"/check-runs?"* ]]; then
    sha=$(sed 's|.*/commits/\([^/]*\)/check-runs.*|\1|' <<<"$url")
    # Filter by check_name from the URL query, as the GitHub API does.
    cn=$(sed 's|.*check_name=\([^&]*\).*|\1|' <<<"$url")
    cn=$(printf '%b' "${cn//%/\\x}")
    var="STUB_CHECK_RUNS_${sha}"
    raw="${!var:-"{\"check_runs\": []}"}"
    d=$(jq -c --arg name "$cn" '{check_runs: [.check_runs[] | select(.name == $name)]}' <<<"$raw")
  elif [[ "$url" =~ /actions/runs/([0-9]+)/attempts/([0-9]+)$ ]]; then
    var="STUB_ATTEMPT_${BASH_REMATCH[1]}_${BASH_REMATCH[2]}"
    if [ -z "${!var:-}" ]; then
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    fi
    d="${!var}"
  elif [[ "$url" =~ /actions/runs/([0-9]+)/jobs\? ]]; then
    var="STUB_JOBS_${BASH_REMATCH[1]}"
    latest='[?&]filter=latest(&|$)'
    if [ -z "${!var:-}" ] || ! [[ "$url" =~ $latest ]]; then
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    fi
    if [[ ${!var} == raw:* ]]; then
      printf '%s\n' "${!var#raw:}"
      exit 0
    fi
    d="${!var}"
  elif [[ "$url" == */actions/runs/"${STUB_TRAIN_RUN_ID:-none}" ]]; then
    d="${STUB_TRAIN_RUN:?}"
  elif [[ "$url" =~ /actions/runs/[0-9]+$ ]]; then
    if [[ ${STUB_TRAIN_RUN_UNAVAILABLE:-} == yes ]]; then
      echo "gh: Service Unavailable (HTTP 503)" >&2
      exit 1
    fi
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1
  elif [[ "$url" == *"/runs?"* ]]; then
    if [[ "$url" == *"event=push"* ]]; then
      d="${STUB_PUSH_RUNS:-"{\"workflow_runs\": []}"}"
    elif [[ "$url" == *"event=merge_group"* ]]; then
      d="${STUB_MG_API_RUNS:-"{\"workflow_runs\": []}"}"
    else
      d="${STUB_DISPATCH_RUNS:-"{\"workflow_runs\": []}"}"
    fi
  fi
fi

d="${d:-"{}"}"
if [ -n "$jf" ]; then
  jq -r "$jf" <<<"$d"
else
  echo "$d"
fi
STUB
chmod +x "$stub_dir/gh"

# --- Fixture builders ---

# Staging push CI run as the runs API returns it: staging_push_response <tree> [<head>]
# [<attempts>], at staging_head with one attempt by default.
staging_push_response() {
  jq -n --argjson id "$staging_run_id" --arg branch "$staging_branch" \
    --arg head "${2:-$staging_head}" --arg tree "$1" --argjson suite "$staging_suite" \
    --argjson attempt "${3:-1}" \
    '{"workflow_runs": [{id: $id, event: "push", head_branch: $branch,
      head_sha: $head, head_commit: {tree_id: $tree}, conclusion: "success",
      check_suite_id: $suite, run_attempt: $attempt}]}'
}

# Train dispatch CI run: train_dispatch_response <tree> [<branch>] [<attempts>]. By default on
# train_branch, with one attempt; attempts sets which account started each.
train_dispatch_response() {
  jq -n --argjson id "$train_run_id" --arg branch "${2:-$train_branch}" \
    --arg head "$train_head" --arg tree "$1" --argjson suite "$train_suite" \
    --argjson attempt "${3:-1}" \
    '{"workflow_runs": [{id: $id, event: "workflow_dispatch", head_branch: $branch,
      head_sha: $head, head_commit: {tree_id: $tree}, conclusion: "success",
      check_suite_id: $suite, run_attempt: $attempt}]}'
}

# event-fields.json as ci.yaml's "Record dispatch inputs" step writes it for a dispatch of <ref>:
# event_fields <ref> [<job>] [<two-builds-previous>], each input empty unless given.
event_fields() {
  jq -nc --arg ref "$1" --arg job "${2:-}" --arg previous "${3:-}" \
    '{event_name: "workflow_dispatch", sha: "", ref: $ref, pull_request: null,
      inputs: {request_id: "", job: $job, fresh: "false", "daily-comparison": "false",
               "migration-base": "", "two-builds-previous": $previous}}'
}

# attempts <run id> <login>[:<conclusion>]...: the account that started each attempt of the run,
# attempt 1 first, and the attempt's conclusion, success unless given, as the attempts API serves
# them; an attempt not given has none to read.
attempts() {
  local id=$1 n=1 var spec
  shift
  for var in $(compgen -v "STUB_ATTEMPT_${id}_"); do unset "$var"; done
  for spec in "$@"; do
    export "STUB_ATTEMPT_${id}_${n}=$(jq -nc --argjson n "$n" --arg login "${spec%%:*}" \
      --arg conclusion "$([[ $spec == *:* ]] && echo "${spec#*:}" || echo success)" \
      '{run_attempt: $n, triggering_actor: {login: $login}, conclusion: $conclusion}')"
    n=$((n + 1))
  done
}

# latest_jobs <run id> <name>=<conclusion>...: the jobs of the run's latest attempt, as
# `actions/runs/<id>/jobs?filter=latest` serves them; the conclusion `null` is a job not ended.
latest_jobs() {
  local id=$1 spec
  shift
  export "STUB_JOBS_${id}=$(for spec in "$@"; do
    jq -nc --arg name "${spec%=*}" --arg conclusion "${spec##*=}" \
      '{name: $name, conclusion: (if $conclusion == "null" then null else $conclusion end)}'
  done | jq -sc '{total_count: length, jobs: .}')"
}

# Check-runs response with one passing ci-ok keyed to a suite.
passing_ci_ok_suite() {
  jq -n --arg name "$1" --argjson suite "$2" \
    '{"check_runs": [{name: $name, conclusion: "success", check_suite: {id: $suite}}]}'
}

native_suite=136987866030
native_run_id=123
native_runs() {
  jq -n --arg sha "$queued_sha" --argjson suite "$native_suite" --argjson id "$native_run_id" \
    --arg branch gh-readonly-queue/main/pr-1-fixture '{"workflow_runs": [
      {id: $id, event: "merge_group", head_branch: $branch, head_sha: $sha, conclusion: "success", check_suite_id: $suite, run_attempt: 1},
      {id: ($id + 1), event: "merge_group", head_branch: $branch, head_sha: $sha, conclusion: "failure", check_suite_id: ($suite + 1), run_attempt: 1}
    ]}'
}

no_runs='{"workflow_runs": []}'
no_check_runs='{"check_runs": []}'

# run_tree_check <COMMIT_SHA> <COMMIT_TREE>: runs the script with the stub; out holds its
# stdout and err its stderr.
run_tree_check() {
  set +e
  out=$(COMMIT_SHA="$1" COMMIT_TREE="$2" GITHUB_REPOSITORY="$repo" \
    RELEASE_TREE_CHECK_GH="$stub_dir/gh" \
    timeout 60 "$script_dir/release-tree-check.sh" 2>"$work/err")
  status=$?
  set -e
  err=$(<"$work/err")
}

# =============================================================================
# The prefix and final cases use the SAME staging push run and check-suite fixture.
# Only the requested commit and tree change, so the tree_id filter is what makes
# the difference: the prefix tree does not match and the final tree does.
# =============================================================================

# Shared setup: the staging push CI run with the tested tree and passing ci-ok.
staging_fixture=$(staging_push_response "$tested_tree")
staging_ci_ok_fixture=$(passing_ci_ok_suite ci-ok "$staging_suite")

echo "=== Merge-bot group: prefix commit (untested tree) is not released ==="

echo "case: prefix commit has no matching CI run"
export STUB_PUSH_RUNS="$staging_fixture"
export STUB_DISPATCH_RUNS="$no_runs"
export "STUB_CHECK_RUNS_${prefix_sha}=$no_check_runs"
# The staging head's ci-ok is seeded — it would match if the tree filter let the run through.
export "STUB_CHECK_RUNS_${staging_head}=$staging_ci_ok_fixture"
run_tree_check "$prefix_sha" "$prefix_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"

# =============================================================================
echo "=== Merge-bot group: last commit (tested tree) is released ==="
# =============================================================================

echo "case: last commit's tree matches the staging push run"
# Same fixtures as prefix: same run, same ci-ok. Only the commit and tree differ.
export STUB_PUSH_RUNS="$staging_fixture"
export STUB_DISPATCH_RUNS="$no_runs"
export "STUB_CHECK_RUNS_${tested_sha}=$no_check_runs"
export "STUB_CHECK_RUNS_${staging_head}=$staging_ci_ok_fixture"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a staging push re-run whose latest attempt left a test job skipped is NOT released"
# ci-ok's first step fails any attempt of a staging push after the first where ci-ok runs; the
# check does not rest on that step.
STUB_PUSH_RUNS=$(staging_push_response "$tested_tree" "$staging_head" 2)
export STUB_PUSH_RUNS
latest_jobs "$staging_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=skipped" "ci-ok=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped test job" "$(contains "$err" "has 2 attempts, and in its latest attempt test-browser (1) concluded skipped")"

# =============================================================================
echo "=== Staging push uses plain ci-ok, not ci-ok (dispatch) ==="
# =============================================================================

echo "case: staging push with only ci-ok (dispatch) in its suite is NOT released"
# If the script wrongly asked for ci-ok (dispatch) on a push event, this would pass.
STUB_PUSH_RUNS=$(staging_push_response "$tested_tree")
export STUB_PUSH_RUNS
export STUB_DISPATCH_RUNS="$no_runs"
export "STUB_CHECK_RUNS_${tested_sha}=$no_check_runs"
# Only ci-ok (dispatch) in the suite — wrong name for a push event.
export "STUB_CHECK_RUNS_${staging_head}=$(passing_ci_ok_suite "ci-ok (dispatch)" "$staging_suite")"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested (wrong name)" "$(is "$out" "tested=false")"

# =============================================================================
echo "=== Merge queue: queue-landed commit is released ==="
# =============================================================================

echo "case: merge-group run at commit with passing ci-ok"
STUB_MG_API_RUNS=$(native_runs)
export STUB_MG_API_RUNS
export "STUB_CHECK_RUNS_${queued_sha}=$(passing_ci_ok_suite ci-ok "$native_suite")"
export STUB_PUSH_RUNS="$no_runs"
export STUB_DISPATCH_RUNS="$no_runs"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a successful queue run cannot borrow a passing ci-ok from a failed run's suite"
export "STUB_CHECK_RUNS_${queued_sha}=$(passing_ci_ok_suite ci-ok "$((native_suite + 1))")"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested (different suite at the same head)" "$(is "$out" "tested=false")"

echo "case: merge-group run with failing ci-ok is NOT released"
export "STUB_CHECK_RUNS_${queued_sha}=$no_check_runs"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"

echo "case: a merge-group run re-run after a cancel that left a test job skipped is NOT released"
# A merge group's ci-ok runs on a cancelled attempt too, under always(); the check reads the latest
# attempt's test jobs whatever ci-ok's judge did with the skip.
STUB_MG_API_RUNS=$(native_runs | jq -c '.workflow_runs[0].run_attempt = 2')
export STUB_MG_API_RUNS
export "STUB_CHECK_RUNS_${queued_sha}=$(passing_ci_ok_suite ci-ok "$native_suite")"
latest_jobs "$native_run_id" "targets=success" "test-arm64 (1)=skipped" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped test job" "$(contains "$err" "run $native_run_id on gh-readonly-queue/main/pr-1-fixture has 2 attempts, and in its latest attempt test-arm64 (1) concluded skipped")"

echo "case: a merge-group run re-run whose latest attempt passed every test job is released"
latest_jobs "$native_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a merge-group run on its third attempt whose latest attempt left a test job skipped is NOT released"
STUB_MG_API_RUNS=$(native_runs | jq -c '.workflow_runs[0].run_attempt = 3')
export STUB_MG_API_RUNS
latest_jobs "$native_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=skipped" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped test job" "$(contains "$err" "run $native_run_id on gh-readonly-queue/main/pr-1-fixture has 3 attempts, and in its latest attempt test-browser (1) concluded skipped")"

echo "case: a merge-group run whose attempt count is too large to read is NOT released"
# A merge-group run has no account loop, so only the read of the latest attempt holds the count to
# four digits.
STUB_MG_API_RUNS=$(native_runs | jq -c '.workflow_runs[0].run_attempt = 9223372036854775808')
export STUB_MG_API_RUNS
latest_jobs "$native_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no attempt count" "$(contains "$err" "run $native_run_id on gh-readonly-queue/main/pr-1-fixture has no attempt count to read")"

echo "case: a merge-group run with no attempt count to read is NOT released"
STUB_MG_API_RUNS=$(native_runs | jq -c '.workflow_runs[0] |= del(.run_attempt)')
export STUB_MG_API_RUNS
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no attempt count" "$(contains "$err" "run $native_run_id on gh-readonly-queue/main/pr-1-fixture has no attempt count to read")"

echo "case: a passing merge-group run listed after one the latest-attempt read refused is released"
# A refused run moves the check on to the next run; it does not end the event's list.
STUB_MG_API_RUNS=$(native_runs | jq -c '.workflow_runs[0].run_attempt = 2
  | .workflow_runs += [.workflow_runs[0] + {id: (.workflow_runs[0].id + 2),
      check_suite_id: (.workflow_runs[0].check_suite_id + 2), run_attempt: 1}]')
export STUB_MG_API_RUNS
export "STUB_CHECK_RUNS_${queued_sha}=$(passing_ci_ok_suite ci-ok "$((native_suite + 2))")"
latest_jobs "$native_run_id" "targets=success" "test-arm64 (1)=skipped" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"
check "refused the re-run first" "$(contains "$err" "run $native_run_id on gh-readonly-queue/main/pr-1-fixture has 2 attempts, and in its latest attempt test-arm64 (1) concluded skipped")"
check "counted the next run" "$(contains "$err" "tested by merge_group CI run $((native_run_id + 2)) ")"
unset STUB_MG_API_RUNS

# =============================================================================
echo "=== Train dispatch: ci-ok (dispatch) for off-main dispatch ==="
# =============================================================================

echo "case: train dispatch on force-march with ci-ok (dispatch) is released"
export STUB_PUSH_RUNS="$no_runs"
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree")
export STUB_DISPATCH_RUNS
export "STUB_CHECK_RUNS_${tested_sha}=$no_check_runs"
export "STUB_CHECK_RUNS_${train_head}=$(passing_ci_ok_suite "ci-ok (dispatch)" "$train_suite")"
export "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields "refs/heads/$train_branch")"
attempts "$train_run_id" "sjawhar-agent[bot]"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a dispatch on the train's prefix in another letter case is NOT released"
# ci.yaml's conditions read Force-March/ as the train's prefix, as GitHub's startsWith ignores
# case, and start ci-ok there for a train actor whatever the dispatch names. The passing ci-ok
# (dispatch) the case above seeded counts only under the prefix as written.
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree" Force-March/gM77)
export STUB_DISPATCH_RUNS
export "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields refs/heads/Force-March/gM77)"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says the branch is no train's" "$(contains "$err" "a dispatch of Force-March/gM77, is on neither main nor a branch under force-march/")"

echo "case: a train actor's re-run of a dispatch that named a job is NOT released"
# Attempt 1, by an actor outside ci-route.sh's TRAIN_ACTORS, took the named route and skipped
# ci-ok; attempt 2, a train actor's re-run of the named job, ran ci-ok again without targets,
# and it passed over the named route's jobs. Only the inputs are the same in every attempt.
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree" "$train_branch" 2)
attempts "$train_run_id" "legion-implementer[bot]" "sjawhar-agent[bot]"
export STUB_DISPATCH_RUNS
export "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields "refs/heads/$train_branch" test-x86_64)"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says the dispatch named a job" "$(contains "$err" "was dispatched with job test-x86_64")"

echo "case: a train dispatch that named two-builds-previous is NOT released"
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree")
export STUB_DISPATCH_RUNS
export "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields "refs/heads/$train_branch" "" legion-envoy-v1.2.2)"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says the dispatch named two-builds-previous" "$(contains "$err" "was dispatched with two-builds-previous legion-envoy-v1.2.2")"

echo "case: a train dispatch whose event-fields artifact cannot be downloaded is NOT released"
unset "STUB_EVENT_FIELDS_${train_run_id}"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no inputs" "$(contains "$err" "has no dispatch inputs to read from an event-fields artifact")"

echo "case: a train dispatch whose event-fields artifact holds no inputs is NOT released"
export "STUB_EVENT_FIELDS_${train_run_id}={\"event_name\": \"workflow_dispatch\"}"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no inputs" "$(contains "$err" "has no dispatch inputs to read from an event-fields artifact")"

echo "case: a train run that another account re-ran in between is NOT released"
# Attempt 1, the train's, failed a test-arm64 leg. Attempt 2, another account's re-run of the
# failed jobs, skipped test-arm64 and ci-ok, whose if: reads the account. Attempt 3, the train
# account's re-run of one test-x86_64 leg, ran ci-ok again, which passed over the skipped
# test-arm64. The inputs are empty, so only the accounts of the attempts tell the run apart.
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree" "$train_branch" 3)
export STUB_DISPATCH_RUNS
export "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields "refs/heads/$train_branch")"
attempts "$train_run_id" "sjawhar-agent[bot]:failure" "legion-implementer[bot]" "sjawhar-agent[bot]"
# The jobs answer gives every test job as passed, unlike the shape above, so that the account
# check alone refuses the run.
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the attempt another account started" "$(contains "$err" "attempt 2, started by legion-implementer\[bot\]")"

echo "case: a train run whose every attempt a train account started and whose legs passed is released"
attempts "$train_run_id" "sjawhar-agent[bot]:failure" "sjawhar" "sjawhar-agent[bot]"
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a train run with an attempt whose account cannot be read is NOT released"
attempts "$train_run_id" "sjawhar-agent[bot]" "sjawhar-agent[bot]"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the attempt it could not read" "$(contains "$err" "attempt 3, whose account could not be read")"

echo "case: a train run whose cancelled attempt left a test job skipped is NOT released"
# Attempt 1, the train account's, was cancelled, and test-arm64, whose if: GitHub read after the
# cancel, was skipped, since its if: holds only while the run is not cancelled. Attempt 2, the
# train account's re-run of one test-x86_64 leg, ran ci-ok again, and ci-ok-judge.sh passes a test
# job skipped while targets succeeded. The inputs are empty and a train account started every
# attempt, so only the test jobs of the latest attempt tell the run apart.
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree" "$train_branch" 2)
export STUB_DISPATCH_RUNS
export "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields "refs/heads/$train_branch")"
attempts "$train_run_id" "sjawhar:cancelled" "sjawhar"
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=skipped" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "private-names (not run)=skipped" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped test job" "$(contains "$err" "has 2 attempts, and in its latest attempt test-arm64 (1) concluded skipped")"

echo "case: a train run whose latest attempt passed every test job after a cancelled one is released"
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "private-names (not run)=skipped" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a train run whose second of three attempts was cancelled and left a browser leg skipped is NOT released"
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree" "$train_branch" 3)
export STUB_DISPATCH_RUNS
attempts "$train_run_id" "sjawhar" "sjawhar:cancelled" "sjawhar"
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=success" "test-arm64 (2)=success" \
  "test-x86_64 (1)=success" "test-browser (1)=success" "test-browser (2)=skipped" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped browser leg" "$(contains "$err" "has 3 attempts, and in its latest attempt test-browser (2) concluded skipped")"

echo "case: a train run re-run after a failed attempt, not a cancelled one, is NOT released over a test job that did not succeed"
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree" "$train_branch" 2)
export STUB_DISPATCH_RUNS
attempts "$train_run_id" "sjawhar-agent[bot]:failure" "sjawhar-agent[bot]"
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=cancelled" \
  "test-browser (1)=success" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the test job that did not succeed" "$(contains "$err" "has 2 attempts, and in its latest attempt test-x86_64 (1) concluded cancelled")"

echo "case: a train run with more than one attempt whose jobs cannot be read is NOT released"
attempts "$train_run_id" "sjawhar:cancelled" "sjawhar"
unset "STUB_JOBS_${train_run_id}"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it could not read the jobs" "$(contains "$err" "has 2 attempts, and the jobs of its latest attempt could not be read")"

echo "case: a train run with more than one attempt whose latest attempt lists no test job is NOT released"
latest_jobs "$train_run_id" "targets=success" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no test job" "$(contains "$err" "has 2 attempts, and its latest attempt lists no test job")"

echo "case: a train run with more than one attempt whose latest attempt has a test job not ended is NOT released"
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=null" \
  "test-browser (1)=success" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the job not ended" "$(contains "$err" "has 2 attempts, and in its latest attempt test-x86_64 (1) concluded nothing yet")"

echo "case: a train run with more than one attempt whose jobs answer is no JSON is NOT released"
export "STUB_JOBS_${train_run_id}=raw:<html>Bad Gateway</html>"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it could not read the jobs" "$(contains "$err" "has 2 attempts, and the jobs of its latest attempt could not be read")"

echo "case: a train run whose attempt count is too large to read is NOT released"
# Bash arithmetic wraps 2^63 to a negative number, so a loop to it would read no attempt's account.
STUB_DISPATCH_RUNS=$(train_dispatch_response "$tested_tree" "$train_branch" 9223372036854775808)
export STUB_DISPATCH_RUNS
attempts "$train_run_id" "legion-implementer[bot]"
latest_jobs "$train_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok (dispatch)=success"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no attempt count" "$(contains "$err" "has no attempt count to read")"

# =============================================================================
echo "=== No runs at all ==="
# =============================================================================

echo "case: commit with no CI runs is not released"
nobody=0000000000000000000000000000000000000001
nobody_tree=0000000000000000000000000000000000000002
export STUB_PUSH_RUNS="$no_runs"
export STUB_DISPATCH_RUNS="$no_runs"
export "STUB_CHECK_RUNS_${nobody}=$no_check_runs"
run_tree_check "$nobody" "$nobody_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"

# =============================================================================
echo "=== Run with failing ci-ok ==="
# =============================================================================

echo "case: tree-matching run with failing ci-ok is NOT released"
STUB_PUSH_RUNS=$(staging_push_response "$tested_tree")
export STUB_PUSH_RUNS
export STUB_DISPATCH_RUNS="$no_runs"
export "STUB_CHECK_RUNS_${tested_sha}=$no_check_runs"
failing=$(jq -n --argjson suite "$staging_suite" \
  '{"check_runs": [{name: "ci-ok", conclusion: "failure", check_suite: {id: $suite}}]}')
export "STUB_CHECK_RUNS_${staging_head}=$failing"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"

# =============================================================================
echo "=== Main dispatch (bypass) uses plain ci-ok ==="
# =============================================================================

bypass_sha=7777777777777777777777777777777777777777
bypass_tree=0000000000000000000000000011111111111111
bypass_run_id=50700000001
bypass_suite=999999990

echo "case: a main dispatch with plain ci-ok and passing test legs is released, whatever account started its attempts"
export STUB_PUSH_RUNS="$no_runs"
# A workflow_dispatch on main uses ci-ok (plain), not ci-ok (dispatch). The bypass check starts it
# as github-actions[bot], no train account; on main no job's if: reads the account, so the
# script reads no attempt of it. Its second attempt makes it read the latest attempt's test jobs.
bypass_dispatch=$(jq -n --argjson id "$bypass_run_id" --arg head "$bypass_sha" \
  --arg tree "$bypass_tree" --argjson suite "$bypass_suite" \
  '{"workflow_runs": [{id: $id, event: "workflow_dispatch", head_branch: "main",
    head_sha: $head, head_commit: {tree_id: $tree}, conclusion: "success",
    check_suite_id: $suite, run_attempt: 2}]}')
export STUB_DISPATCH_RUNS="$bypass_dispatch"
export "STUB_CHECK_RUNS_${bypass_sha}"
export "STUB_CHECK_RUNS_${bypass_sha}=$(passing_ci_ok_suite ci-ok "$bypass_suite")"
export "STUB_EVENT_FIELDS_${bypass_run_id}=$(event_fields refs/heads/main)"
attempts "$bypass_run_id" "github-actions[bot]" "github-actions[bot]"
latest_jobs "$bypass_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$bypass_sha" "$bypass_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a main dispatch whose cancelled attempt left a test job skipped is NOT released"
# A cancel skips a test job on main too, and a re-run of one leg runs ci-ok again over the skip,
# whatever account started it.
attempts "$bypass_run_id" "github-actions[bot]:cancelled" "sjawhar"
latest_jobs "$bypass_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=skipped" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$bypass_sha" "$bypass_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped test job" "$(contains "$err" "has 2 attempts, and in its latest attempt test-x86_64 (1) concluded skipped")"

echo "case: a main dispatch whose latest attempt passed every test job after a cancelled one is released"
latest_jobs "$bypass_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$bypass_sha" "$bypass_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a main dispatch with no attempt count to read is NOT released"
STUB_DISPATCH_RUNS=$(jq -c '.workflow_runs[0] |= del(.run_attempt)' <<<"$bypass_dispatch")
export STUB_DISPATCH_RUNS
run_tree_check "$bypass_sha" "$bypass_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no attempt count" "$(contains "$err" "on main has no attempt count to read")"

# =============================================================================
echo "=== Tree-matching run that did not conclude success ==="
# =============================================================================

echo "case: a run with conclusion=failure and passing ci-ok is NOT released"
# This exercises the run list's .conclusion == "success" check.
failed_run_head=dddddddddddddddddddddddddddddddddddddddd
failed_run_suite=777777770
failed_push=$(jq -n --argjson id 50700000099 --arg head "$failed_run_head" \
  --arg tree "$tested_tree" --argjson suite "$failed_run_suite" \
  '{"workflow_runs": [{id: $id, event: "push", head_branch: "automation/merge-bot/xyz/1",
    head_sha: $head, head_commit: {tree_id: $tree}, conclusion: "failure",
    check_suite_id: $suite, run_attempt: 1}]}')
export STUB_PUSH_RUNS="$failed_push"
export STUB_DISPATCH_RUNS="$no_runs"
export "STUB_CHECK_RUNS_${tested_sha}=$no_check_runs"
export "STUB_CHECK_RUNS_${failed_run_head}=$(passing_ci_ok_suite ci-ok "$failed_run_suite")"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"

echo "=== Release admission: only a tested main commit can supply a release SHA ==="

history="$work/history"
checkout="$work/checkout"
git init -q -b main "$history"
git -C "$history" config user.name "Release admission test"
git -C "$history" config user.email "release-test@example.invalid"
git -C "$history" config core.hooksPath /dev/null
git -C "$history" config commit.gpgSign false
mkdir -p "$history/packages/envoy" "$history/docs"
printf 'base\n' > "$history/packages/envoy/README.md"
git -C "$history" add packages/envoy/README.md
git -C "$history" commit -qm "Base checkout"
project_sha=$(git -C "$history" rev-parse HEAD)

git -C "$history" switch -qc "$staging_branch"
printf 'new service version\n' > "$history/packages/envoy/README.md"
git -C "$history" commit -qam "Stage service changes"
printf 'new service notes\n' > "$history/docs/deployment.md"
git -C "$history" add docs/deployment.md
git -C "$history" commit -qm "Stage the final pull request (docs only)"
stage_sha=$(git -C "$history" rev-parse HEAD)
stage_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')

git -C "$history" switch -q main
printf 'new service version\n' > "$history/packages/envoy/README.md"
git -C "$history" commit -qam "Squash service changes onto main" \
  -m "$(printf 'Train-Run: %s\nTrain-Member: #17 %s' "$staging_run_id" "$stage_sha")"
main_prefix=$(git -C "$history" rev-parse HEAD)
prefix_real_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
check "prefix tree differs from the staged tree" \
  "$([[ "$prefix_real_tree" != "$stage_tree" ]] && echo true || echo false)"
git clone -q --no-checkout "$history" "$checkout"
git -C "$checkout" switch -q --detach "$project_sha"

# The event is a cue; list-runs and check-runs are the evidence read by the real gate.
route_push_runs=$(staging_push_response "$stage_tree" "$stage_sha")
stage_ci_ok=$(passing_ci_ok_suite ci-ok "$staging_suite")
named_stage=$(jq -c '.workflow_runs[0] + {path: ".github/workflows/ci.yaml", status: "completed"}' <<<"$route_push_runs")
export STUB_TRAIN_RUN_ID="$staging_run_id" STUB_TRAIN_RUN="$named_stage"
completion_payload() {
  jq -c --arg repo "$repo" '
    .workflow_runs[0] + {name: "CI", path: ".github/workflows/ci.yaml", status: "completed",
      head_repository: {full_name: $repo}, repository: {full_name: $repo, default_branch: "main"}} |
    {action: "completed", workflow_run: ., repository: .repository}
  ' <<< "$1"
}

push_payload() {
  jq -nc --arg repo "$repo" --arg before "$1" --arg after "$2" '
    {ref: "refs/heads/main", before: $before, after: $after, head_commit: {id: $after},
      deleted: false, forced: false, repository: {full_name: $repo, default_branch: "main"}}
  '
}

run_admission() {
  local event="$1" ref="$2" sha="$3" payload="$4"
  shift 4
  printf '%s\n' "$payload" > "$work/event.json"
  status=0
  out=$(cd "$checkout" &&
    env COMMIT_SHA= COMMIT_TREE= GITHUB_REPOSITORY="$repo" GITHUB_EVENT_NAME="$event" \
      GITHUB_EVENT_PATH="$work/event.json" GITHUB_REF="$ref" GITHUB_SHA="$sha" \
      RELEASE_TREE_CHECK_GH="$stub_dir/gh" \
      STUB_PUSH_RUNS="$no_runs" STUB_DISPATCH_RUNS="$no_runs" \
      "$@" timeout 60 "$script_dir/release-tree-check.sh") || status=$?
}

check_pin() {
  local expected="$1" line actual="" pins=0
  while IFS= read -r line; do
    if [[ "$line" == release_sha=* ]]; then
      actual=${line#release_sha=}
      pins=$((pins + 1))
    fi
  done <<< "$out"
  check "gate makes a decision (exit $status)" "$(is "$status" 0)"
  if [[ "$actual" == "$expected" && "$pins" -le 1 ]]; then
    check "release pin: ${expected:-none}" true
  else
    printf '  gate stdout: %q\n' "$out"
    check "release pin: expected ${expected:-none}, got ${actual:-none} ($pins pin lines)" false
  fi
}

stage_cue=$(completion_payload "$route_push_runs")
echo "case: staging CI completes before its tested tree reaches main"
run_admission workflow_run refs/heads/main "$main_prefix" "$stage_cue" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin ""

git -C "$history" merge -q --squash "$staging_branch"
git -C "$history" commit -qm "Squash the final pull request onto main" \
  -m "$(printf 'Train-Run: %s\nTrain-Member: #18 %s' "$staging_run_id" "$stage_sha")"
main_final=$(git -C "$history" rev-parse HEAD)
git -C "$checkout" fetch -q origin
check "final main tree is the staging tree" "$(is "$(git -C "$history" rev-parse 'HEAD^{tree}')" "$stage_tree")"
check "final main differs from the staging, prefix and checkout SHAs" \
  "$([[ "$main_final" != "$stage_sha" && "$main_final" != "$main_prefix" && "$main_final" != "$project_sha" ]] && echo true || echo false)"
check "final push changes only docs/deployment.md" \
  "$(is "$(git -C "$history" diff --name-only "$main_prefix" "$main_final")" docs/deployment.md)"

echo "case: the docs-only final push pins the tested squash commit"
run_admission push refs/heads/main "$main_final" "$(push_payload "$main_prefix" "$main_final")" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin "$main_final"

echo "case: main CI on another SHA cannot authorize an intermediate train landing"
prefix_run=$(jq -c --arg head "$main_prefix" --arg tree "$prefix_real_tree" \
  '.workflow_runs[0] |= (.head_sha = $head | .head_commit.tree_id = $tree)' <<< "$bypass_dispatch")
foreign_prefix_run=$(jq -c --arg head "$main_final" '.workflow_runs[0].head_sha = $head' <<<"$prefix_run")
run_admission push refs/heads/main "$main_prefix" "$(push_payload "$project_sha" "$main_prefix")" \
  STUB_PUSH_RUNS="$route_push_runs" STUB_DISPATCH_RUNS="$foreign_prefix_run" \
  "STUB_CHECK_RUNS_${main_final}=$(passing_ci_ok_suite ci-ok "$bypass_suite")" \
  "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin ""

echo "case: full main CI at the exact SHA recovers a stale passing train claim"
run_admission workflow_run refs/heads/main "$main_prefix" "$(completion_payload "$prefix_run")" \
  STUB_PUSH_RUNS="$route_push_runs" STUB_DISPATCH_RUNS="$prefix_run" \
  "STUB_CHECK_RUNS_${main_prefix}=$(passing_ci_ok_suite ci-ok "$bypass_suite")" \
  "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin "$main_prefix"

echo "case: a staging cue names a different CI head but pins the tested receiving source"
run_admission workflow_run refs/heads/main "$main_final" "$stage_cue" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin "$main_final"

echo "case: a stale untested receiving SHA cannot use a tested current tip"
run_admission workflow_run refs/heads/main "$main_prefix" "$stage_cue" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin ""

echo "case: the tested staging SHA is not a receiving source on main"
run_admission workflow_run refs/heads/main "$stage_sha" "$stage_cue" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin ""

echo "case: listener branch dispatch does not get a production pin even when main is tested"
listener_dispatch=$(jq -nc --arg repo "$repo" --arg ref "$staging_branch" '
  {ref: $ref, workflow: ".github/workflows/release-envoy-listener.yaml",
    inputs: {request_id: "candidate-test"}, repository: {full_name: $repo, default_branch: "main"}}
')
run_admission workflow_dispatch "refs/heads/$staging_branch" "$stage_sha" "$listener_dispatch" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin ""

printf 'emergency service fix\n' > "$history/packages/envoy/README.md"
git -C "$history" commit -qam "Emergency push to main"
main_bypass=$(git -C "$history" rev-parse HEAD)
bypass_real_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
git -C "$checkout" fetch -q origin

echo "case: an emergency push does not get a pin before full CI"
run_admission push refs/heads/main "$main_bypass" "$(push_payload "$main_final" "$main_bypass")"
check_pin ""

# One attempt, so these cases reach the run's ci-ok read without a jobs answer for its latest
# attempt; bypass_dispatch has two.
bypass_runs=$(jq -c --arg head "$main_bypass" --arg tree "$bypass_real_tree" \
  '.workflow_runs[0] |= (.head_sha = $head | .head_commit.tree_id = $tree | .run_attempt = 1)' <<< "$bypass_dispatch")
bypass_ci_ok=$(passing_ci_ok_suite ci-ok "$bypass_suite")
echo "case: failed emergency CI does not get a pin even with a passing ci-ok"
bypass_failed=$(jq -c '.workflow_runs[0].conclusion = "failure"' <<< "$bypass_runs")
run_admission workflow_run refs/heads/main "$main_bypass" "$(completion_payload "$bypass_failed")" \
  STUB_DISPATCH_RUNS="$bypass_failed" "STUB_CHECK_RUNS_${main_bypass}=$bypass_ci_ok"
check_pin ""

echo "case: a successful partial run cannot borrow ci-ok from another suite"
bypass_foreign_ci_ok=$(passing_ci_ok_suite ci-ok "$staging_suite")
run_admission workflow_run refs/heads/main "$main_bypass" "$(completion_payload "$bypass_runs")" \
  STUB_DISPATCH_RUNS="$bypass_runs" "STUB_CHECK_RUNS_${main_bypass}=$bypass_foreign_ci_ok"
check_pin ""

echo "case: completed full CI pins the emergency main SHA"
run_admission workflow_run refs/heads/main "$main_bypass" "$(completion_payload "$bypass_runs")" \
  STUB_DISPATCH_RUNS="$bypass_runs" "STUB_CHECK_RUNS_${main_bypass}=$bypass_ci_ok"
check_pin "$main_bypass"

echo "case: a tested receiving SHA remains eligible after an untested main push"
run_admission push refs/heads/main "$main_final" "$(push_payload "$main_prefix" "$main_final")" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok"
check_pin "$main_final"

echo "case: a hand train's X -> Y -> X sequence releases both copies of X only"
hand_runs=$(train_dispatch_response "$stage_tree")
hand_receipt=$(jq -c '.workflow_runs[0] + {path: ".github/workflows/ci.yaml", status: "completed"}' <<<"$hand_runs")
hand_ci_ok=$(passing_ci_ok_suite "ci-ok (dispatch)" "$train_suite")
export "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields "refs/heads/$train_branch")"
attempts "$train_run_id" "sjawhar-agent[bot]"

git -C "$history" restore --source="$main_final" packages/envoy/README.md
git -C "$history" commit -qam "Hand train: first X" \
  -m "$(printf 'Train-Run: %s\nTrain-Member: #19 %s' "$train_run_id" "$stage_sha")"
first_x=$(git -C "$history" rev-parse HEAD)
printf 'temporary service change\n' >> "$history/packages/envoy/README.md"
git -C "$history" commit -qam "Hand train: Y" \
  -m "$(printf 'Train-Run: %s\nTrain-Member: #20 %s' "$train_run_id" "$stage_sha")"
middle_y=$(git -C "$history" rev-parse HEAD)
git -C "$history" revert --no-commit "$middle_y"
git -C "$history" commit -qm "Hand train: last X" \
  -m "$(printf 'Train-Run: %s\nTrain-Member: #21 %s' "$train_run_id" "$stage_sha")"
last_x=$(git -C "$history" rev-parse HEAD)
git -C "$checkout" fetch -q origin
check "the first X has the tested tree" "$(is "$(git -C "$history" rev-parse "$first_x^{tree}")" "$stage_tree")"
check "Y has a different tree" "$([[ $(git -C "$history" rev-parse "$middle_y^{tree}") != "$stage_tree" ]] && echo true || echo false)"
check "the last X restored the tested tree" "$(is "$(git -C "$history" rev-parse "$last_x^{tree}")" "$stage_tree")"
for arrival in "$first_x" "$middle_y" "$last_x"; do
  run_admission push refs/heads/main "$arrival" "$(push_payload "$(git -C "$history" rev-parse "$arrival^")" "$arrival")" \
    STUB_TRAIN_RUN_ID="$train_run_id" STUB_TRAIN_RUN="$hand_receipt" "STUB_CHECK_RUNS_${train_head}=$hand_ci_ok"
  if [[ $arrival == "$middle_y" ]]; then check_pin ""; else check_pin "$arrival"; fi
done

git -C "$history" commit -q --allow-empty -m "Hand train: split CI" \
  -m "$(printf 'Train-Run: %s\nTrain-Run: %s\nTrain-Member: #22 %s' "$train_run_id" "$((train_run_id + 1))" "$stage_sha")"
split_sha=$(git -C "$history" rev-parse HEAD)
git -C "$checkout" fetch -q origin
split_push=$(push_payload "$last_x" "$split_sha")
split_main_runs=$(jq -c --arg head "$split_sha" --arg tree "$stage_tree" \
  '.workflow_runs[0] |= (.head_sha = $head | .head_commit.tree_id = $tree)' <<<"$bypass_dispatch")

echo "case: a split landing cannot reuse passing staging CI or partial train CI on its tree"
run_admission push refs/heads/main "$split_sha" "$split_push" \
  STUB_PUSH_RUNS="$route_push_runs" "STUB_CHECK_RUNS_${stage_sha}=$stage_ci_ok" \
  STUB_TRAIN_RUN_ID="$train_run_id" STUB_TRAIN_RUN="$hand_receipt" \
  STUB_DISPATCH_RUNS="$hand_runs" "STUB_CHECK_RUNS_${train_head}=$hand_ci_ok" \
  "STUB_EVENT_FIELDS_${train_run_id}=$(event_fields "refs/heads/$train_branch" test-arm64)"
check_pin ""

echo "case: a split landing cannot use partial main CI at its exact SHA"
run_admission push refs/heads/main "$split_sha" "$split_push" \
  STUB_DISPATCH_RUNS="$split_main_runs" "STUB_CHECK_RUNS_${split_sha}=$bypass_ci_ok" \
  "STUB_EVENT_FIELDS_${bypass_run_id}=$(event_fields refs/heads/main test-arm64)"
check_pin ""

echo "case: full main CI on the split landing's exact SHA supplies a pin"
run_admission workflow_run refs/heads/main "$split_sha" "$(completion_payload "$split_main_runs")" \
  STUB_DISPATCH_RUNS="$split_main_runs" "STUB_CHECK_RUNS_${split_sha}=$bypass_ci_ok"
check_pin "$split_sha"

git -C "$history" commit -q --allow-empty -m "Direct landing with an invalid train claim" \
  -m "$(printf 'Train-Run: %s\nTrain-Member: #23 %s' "$((staging_run_id + 1))" "$stage_sha")"
invalid_sha=$(git -C "$history" rev-parse HEAD)
git -C "$checkout" fetch -q origin
invalid_push=$(push_payload "$split_sha" "$invalid_sha")
invalid_main_runs=$(jq -c --arg head "$invalid_sha" '.workflow_runs[0].head_sha = $head' <<<"$split_main_runs")

echo "case: a missing named run cannot borrow full main CI on a different SHA with the same tree"
run_admission push refs/heads/main "$invalid_sha" "$invalid_push" \
  STUB_DISPATCH_RUNS="$split_main_runs" "STUB_CHECK_RUNS_${split_sha}=$bypass_ci_ok"
check_pin ""

echo "case: a missing named run does not block full main CI on the receiving SHA"
run_admission workflow_run refs/heads/main "$invalid_sha" "$(completion_payload "$invalid_main_runs")" \
  STUB_DISPATCH_RUNS="$invalid_main_runs" "STUB_CHECK_RUNS_${invalid_sha}=$bypass_ci_ok"
check_pin "$invalid_sha"

echo "case: a failed named run read does not fall back, even with full CI on the receiving SHA"
run_admission workflow_run refs/heads/main "$invalid_sha" "$(completion_payload "$invalid_main_runs")" \
  STUB_TRAIN_RUN_UNAVAILABLE=yes STUB_DISPATCH_RUNS="$invalid_main_runs" "STUB_CHECK_RUNS_${invalid_sha}=$bypass_ci_ok"
check "the error fails the gate" "$(is "$status" 1)"
check "the failed gate does not issue a release pin" "$(is "$out" "")"

echo "case: an unsuccessful named run does not block full main CI on the receiving SHA"
stale_receipt=$(jq -c --argjson id "$((staging_run_id + 1))" \
  '.id = $id | .conclusion = "failure"' <<<"$named_stage")
run_admission workflow_run refs/heads/main "$invalid_sha" "$(completion_payload "$invalid_main_runs")" \
  STUB_TRAIN_RUN_ID="$((staging_run_id + 1))" STUB_TRAIN_RUN="$stale_receipt" \
  STUB_DISPATCH_RUNS="$invalid_main_runs" "STUB_CHECK_RUNS_${invalid_sha}=$bypass_ci_ok"
check_pin "$invalid_sha"

# =============================================================================
summary "release-tree-check"
