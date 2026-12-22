#!/usr/bin/env bash
# Tests for `release-tree-check.sh`: whether a main commit's tree was tested by a passing CI run,
# so that a release is cut only from a tree some CI run passed.
#
# release-tree-check.sh fetches data from GitHub through gh and makes the decision. Each case
# sets RELEASE_TREE_CHECK_GH to a stub gh that returns fixture data, sets COMMIT_SHA, COMMIT_TREE
# and GITHUB_REPOSITORY, and runs the script. The stub handles `gh run list` and `gh api` with
# their --jq flag, keying fixtures on the URL, so the script's own jq filters (including the
# tree_id select) run against the fixture data and produce the right answer for each tree.
#
# Run from anywhere: .github/scripts/release-tree-check.test.sh
# CI runs it as //.github/scripts:release_tree_check_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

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
elif [ "${a[0]}" = run ]; then
  # gh run list serves only the fields its --json names, so a field the script stops asking for
  # is missing here too.
  fields=""
  i=0
  while [ $i -lt ${#a[@]} ]; do
    [ "${a[$i]}" = "--json" ] && { fields="${a[$((i+1))]}"; break; }
    i=$((i+1))
  done
  d=$(jq -c --arg fields "$fields" '($fields | split(",")) as $keep
    | [.[] | with_entries(select(.key as $k | any($keep[]; . == $k)))]' <<<"${STUB_MG_RUNS:-[]}")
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
  elif [[ "$url" == *"/runs?"* ]]; then
    if [[ "$url" == *"event=push"* ]]; then
      d="${STUB_PUSH_RUNS:-"{\"workflow_runs\": []}"}"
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

# Staging push CI run as the runs API returns it: staging_push_response <tree> [<attempts>], one
# attempt by default.
staging_push_response() {
  jq -n --argjson id "$staging_run_id" --arg branch "$staging_branch" \
    --arg head "$staging_head" --arg tree "$1" --argjson suite "$staging_suite" \
    --argjson attempt "${2:-1}" \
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

# Check-runs response with one passing ci-ok (no suite filter needed for rule A).
passing_ci_ok() {
  jq -n --arg name "${1:-ci-ok}" '{"check_runs": [{name: $name, conclusion: "success", check_suite: {id: 0}}]}'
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
export STUB_MG_RUNS='[]'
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
export STUB_MG_RUNS='[]'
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
STUB_PUSH_RUNS=$(staging_push_response "$tested_tree" 2)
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
export STUB_MG_RUNS='[]'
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
mg_run_id=50700000042
mg_runs=$(jq -n --arg sha "$queued_sha" --argjson id "$mg_run_id" \
  '[{conclusion: "success", headSha: $sha, workflowName: "CI", databaseId: $id, attempt: 1}]')
export STUB_MG_RUNS="$mg_runs"
export "STUB_CHECK_RUNS_${queued_sha}=$(passing_ci_ok)"
export STUB_PUSH_RUNS="$no_runs"
export STUB_DISPATCH_RUNS="$no_runs"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: merge-group run with failing ci-ok is NOT released"
export "STUB_CHECK_RUNS_${queued_sha}=$no_check_runs"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"

echo "case: a merge-group run re-run after a cancel that left a test job skipped is NOT released"
# A merge group's ci-ok runs on a cancelled attempt too, under always(); the check reads the latest
# attempt's test jobs whatever ci-ok's judge did with the skip.
STUB_MG_RUNS=$(jq -c '.[0].attempt = 2' <<<"$mg_runs")
export STUB_MG_RUNS
export "STUB_CHECK_RUNS_${queued_sha}=$(passing_ci_ok)"
latest_jobs "$mg_run_id" "targets=success" "test-arm64 (1)=skipped" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped test job" "$(contains "$err" "merge-group run $mg_run_id has 2 attempts, and in its latest attempt test-arm64 (1) concluded skipped")"

echo "case: a merge-group run re-run whose latest attempt passed every test job is released"
latest_jobs "$mg_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "tested" "$(is "$out" "tested=true")"

echo "case: a merge-group run on its third attempt whose latest attempt left a test job skipped is NOT released"
STUB_MG_RUNS=$(jq -c '.[0].attempt = 3' <<<"$mg_runs")
export STUB_MG_RUNS
latest_jobs "$mg_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=skipped" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "names the skipped test job" "$(contains "$err" "merge-group run $mg_run_id has 3 attempts, and in its latest attempt test-browser (1) concluded skipped")"

echo "case: a merge-group run whose attempt count is too large to read is NOT released"
# Rule A has no account loop, so only the read of the latest attempt holds the count to four digits.
STUB_MG_RUNS=$(jq -c '.[0].attempt = 9223372036854775808' <<<"$mg_runs")
export STUB_MG_RUNS
latest_jobs "$mg_run_id" "targets=success" "test-arm64 (1)=success" "test-x86_64 (1)=success" \
  "test-browser (1)=success" "ci-ok=success"
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no attempt count" "$(contains "$err" "merge-group run $mg_run_id has no attempt count to read")"

echo "case: a merge-group run with no attempt count to read is NOT released"
STUB_MG_RUNS=$(jq -c '.[0] |= del(.attempt)' <<<"$mg_runs")
export STUB_MG_RUNS
run_tree_check "$queued_sha" "$queued_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"
check "says it read no attempt count" "$(contains "$err" "merge-group run $mg_run_id has no attempt count to read")"

# =============================================================================
echo "=== Train dispatch: ci-ok (dispatch) for off-main dispatch ==="
# =============================================================================

echo "case: train dispatch on force-march with ci-ok (dispatch) is released"
export STUB_MG_RUNS='[]'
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

echo "case: a train run whose every attempt a train account started is released"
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
export STUB_MG_RUNS='[]'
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
export STUB_MG_RUNS='[]'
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

echo "case: main dispatch with plain ci-ok is released, whatever account started its attempts"
export STUB_MG_RUNS='[]'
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
# This exercises the .conclusion == "success" check in rule B.
failed_run_head=dddddddddddddddddddddddddddddddddddddddd
failed_run_suite=777777770
failed_push=$(jq -n --argjson id 50700000099 --arg head "$failed_run_head" \
  --arg tree "$tested_tree" --argjson suite "$failed_run_suite" \
  '{"workflow_runs": [{id: $id, event: "push", head_branch: "automation/merge-bot/xyz/1",
    head_sha: $head, head_commit: {tree_id: $tree}, conclusion: "failure",
    check_suite_id: $suite, run_attempt: 1}]}')
export STUB_MG_RUNS='[]'
export STUB_PUSH_RUNS="$failed_push"
export STUB_DISPATCH_RUNS="$no_runs"
export "STUB_CHECK_RUNS_${tested_sha}=$no_check_runs"
export "STUB_CHECK_RUNS_${failed_run_head}=$(passing_ci_ok_suite ci-ok "$failed_run_suite")"
run_tree_check "$tested_sha" "$tested_tree"
check "decides" "$(is "$status" 0)"
check "not tested" "$(is "$out" "tested=false")"

# =============================================================================
summary "release-tree-check"
