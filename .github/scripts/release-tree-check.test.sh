#!/usr/bin/env bash
# Run from anywhere; //:release_tree_check_test supplies the checker and its tools.
set -euo pipefail

checker=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/release-tree-check.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-tree-check.XXXXXXXX")
if [[ ${RELEASE_TREE_CHECK_KEEP_FIXTURES:-} == 1 ]]; then
  printf 'Release tree check fixtures: %s\n' "$work"
else
  trap 'rm -rf -- "$work"' EXIT
fi

cat > "$work/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
unexpected_request() {
  printf 'unexpected API request: %q\n' "$*" > "$FIXTURES/unexpected-gh"
  exit 2
}

[[ ${FAIL_READ:-} != all && $# -ge 3 && $1 == api && $2 == --paginate ]] ||
  unexpected_request "$@"
case "$3" in
  "repos/$GITHUB_REPOSITORY/commits/"*'/statuses?per_page=100')
    [[ ${FAIL_READ:-} != trusted ]] || unexpected_request "$@"
    [[ $# == 3 ]] || unexpected_request "$@"
    sha=${3#*/commits/}
    sha=${sha%/statuses\?per_page=100}
    [[ $sha =~ ^[0-9a-f]{40}$ ]] || unexpected_request "$@"
    if [[ -f $FIXTURES/statuses-$sha ]]; then
      cat "$FIXTURES/statuses-$sha"
    else
      printf '[]\n'
    fi
    [[ ${FAIL_READ:-} != "$sha" ]]
    ;;
  graphql)
    [[ ${FAIL_READ:-} != trusted ]] || unexpected_request "$@"
    [[ $# == 9 && $4 == -f && $5 == "owner=${GITHUB_REPOSITORY%%/*}" &&
        $6 == -f && $7 == "name=${GITHUB_REPOSITORY#*/}" &&
        $8 == -f && $9 == query=*'"refs/heads/automation/merge-bot/"'* ]] ||
      unexpected_request "$@"
    cat "$FIXTURES/train-refs"
    [[ ${FAIL_READ:-} != graphql ]]
    ;;
  "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=push&branch=main&head_sha=$GITHUB_SHA&per_page=100")
    [[ $# == 3 ]] || unexpected_request "$@"
    if [[ -s $FIXTURES/ci-jobs-read && -f $FIXTURES/ci-runs-after-jobs ]]; then
      cat "$FIXTURES/ci-runs-after-jobs"
    elif [[ -f $FIXTURES/ci-runs ]]; then
      cat "$FIXTURES/ci-runs"
    else
      printf '{"total_count":0,"workflow_runs":[]}\n'
    fi
    [[ ${FAIL_READ:-} != ci-runs ]]
    ;;
  "repos/$GITHUB_REPOSITORY/actions/runs/"*'/jobs?per_page=100')
    [[ $# == 3 && $3 =~ /actions/runs/([0-9]+)/attempts/([0-9]+)/jobs\?per_page=100$ ]] ||
      unexpected_request "$@"
    jobs="ci-jobs-${BASH_REMATCH[1]}-${BASH_REMATCH[2]}"
    [[ -f $FIXTURES/$jobs ]] || unexpected_request "$@"
    printf '%s\n' "$jobs" > "$FIXTURES/ci-jobs-read"
    cat "$FIXTURES/$jobs"
    [[ ${FAIL_READ:-} != "$jobs" ]]
    ;;
  *) unexpected_request "$@" ;;
esac
STUB
chmod +x "$work/gh"
export RELEASE_TREE_CHECK_GH="$work/gh" FIXTURES="$work" GITHUB_REPOSITORY=example/widgets
actor_id=900001
other_actor_id=900002
export LEGION_FULL_SUITE_STATUS_ACTOR_ID="$actor_id"
train_branch=automation/merge-bot/group/1

status_page() {
  jq -nc --argjson actor "$1" --arg state "${2:-success}" \
    --arg url "${3-https://ci.example.invalid/builds/1}" --arg context "${4:-legion/full-suite}" '
    [{state: $state, context: $context, creator: {id: $actor}, target_url: $url}]'
}

train_page() {
  jq -nc --arg sha "$1" --arg tree "$2" --argjson more "${3:-false}" '
    {data: {repository: {refs: {
      nodes: [{target: {oid: $sha, tree: {oid: $tree}}}],
      pageInfo: {hasNextPage: $more, endCursor: "fixture-\($sha)"}
    }}}}'
}

expect() {
  local label=$1 want=$2 out status=0
  shift 2
  : > "$work/unexpected-gh"
  : > "$work/ci-jobs-read"
  out=$(env "$@" bash "$checker") || status=$?
  if [[ -s $work/unexpected-gh ]]; then
    printf '%s: %s\n' "$label" "$(<"$work/unexpected-gh")" >&2
    exit 1
  fi
  if [[ $want == error ]]; then
    if [[ $status != 0 && -z $out ]]; then
      printf '%s: error without a verdict\n' "$label"
      return
    fi
  elif [[ $status == 0 && $out == "$want" ]]; then
    printf '%s: matched expected verdict\n' "$label"
    return
  fi
  printf '%s: wanted %q, got exit %s and stdout %q\n' "$label" "$want" "$status" "$out" >&2
  exit 1
}

# A real shallow checkout, with an independent staging commit and a moving origin/main.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file
export GIT_AUTHOR_NAME='Release fixture' GIT_AUTHOR_EMAIL=release-test@example.invalid
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
history="$work/history"
checkout="$work/checkout"
git init -q --object-format=sha1 -b main "$history"
git -C "$history" config uploadpack.allowFilter true
printf 'base\n' > "$history/service"
git -C "$history" add service
git -C "$history" commit -qm 'Base checkout'
checkout_sha=$(git -C "$history" rev-parse HEAD)
base_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
git -C "$history" branch automation/merge-bot/group/0 "$checkout_sha"
git clone -q --depth=1 "file://$history" "$checkout"

git -C "$history" switch -qc "$train_branch"
printf 'new service version\n' > "$history/service"
git -C "$history" commit -qam 'Stage the service change'
printf 'new service notes\n' > "$history/notes"
git -C "$history" add notes
git -C "$history" commit -qm 'Stage the docs change'
stage_sha=$(git -C "$history" rev-parse HEAD)
stage_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
git -C "$checkout" fetch -q origin "refs/heads/$train_branch"

git -C "$history" switch -q main
git -C "$history" checkout "$stage_sha" -- service
git -C "$history" commit -qm 'First squash on main'
prefix_sha=$(git -C "$history" rev-parse HEAD)
[[ $(git -C "$history" rev-parse 'HEAD^{tree}') != "$stage_tree" ]]
stage_status="$work/statuses-$stage_sha"
stage_page=$(train_page "$stage_sha" "$stage_tree")
passing_status=$(status_page "$actor_id")
failed_status=$(status_page "$actor_id" failure)
printf '%s\n' "$stage_page" > "$work/train-refs"
printf '%s\n' "$passing_status" > "$stage_status"

expect_source() (
  local label=$1 source=$2 want=$3
  shift 3
  cd "$checkout"
  expect "$label" "$want" GITHUB_REF=refs/heads/main GITHUB_SHA="$source" "$@"
)

expect_source 'trusted train status for a different tree cannot release the prefix' "$prefix_sha" tested=false

git -C "$history" checkout "$stage_sha" -- notes
git -C "$history" commit -qm 'Final docs-only squash on main'
final_sha=$(git -C "$history" rev-parse HEAD)
[[ $(git -C "$history" rev-parse 'HEAD^{tree}') == "$stage_tree" ]]
[[ $(git -C "$history" diff --name-only "$prefix_sha" "$final_sha") == notes ]]
[[ $final_sha != "$stage_sha" && $final_sha != "$checkout_sha" ]]
pin_final=$'tested=true\nrelease_sha='"$final_sha"

jq -c --arg sha "$stage_sha" '.[0] | . + {sha: $sha, sender: .creator}' <<< "$passing_status" > "$work/status-event.json"
printf '%s\n' "$(status_page "$other_actor_id")" > "$stage_status"
expect_source 'success from the wrong poster cannot release the matching tree' "$final_sha" tested=false \
  GITHUB_EVENT_NAME=status GITHUB_EVENT_PATH="$work/status-event.json"
status_page "$actor_id" success 'https://ci.example.invalid/builds/1' legion/pull-request > "$stage_status"
expect_source 'success for a different status context cannot release' "$final_sha" tested=false
printf '[]\n' > "$stage_status"
expect_source 'no full-suite status cannot release' "$final_sha" tested=false

for url in '' 'http://ci.example.invalid/builds/1'; do
  status_page "$actor_id" success "$url" > "$stage_status"
  expect_source "success with an unusable target URL ($url) cannot release" "$final_sha" tested=false
done
status_page "$actor_id" success 'https://' > "$stage_status"
expect_source 'bare HTTPS scheme cannot release' "$final_sha" tested=false
jq -c '.[0].creator.id |= tostring' <<< "$passing_status" > "$stage_status"
expect_source 'string creator ID cannot release' "$final_sha" tested=false

printf '%s\n' "$(train_page "$checkout_sha" "$base_tree" true)" "$stage_page" > "$work/train-refs"
printf '%s\n' "$passing_status" > "$stage_status"
expect_source 'same tree on a later merge-bot ref page pins the docs-only receiving squash' "$final_sha" "$pin_final" \
  GITHUB_EVENT_NAME=push
expect_source 'a status cue cannot substitute its head for the receiving SHA' "$final_sha" "$pin_final" \
  GITHUB_EVENT_NAME=status GITHUB_EVENT_PATH="$work/status-event.json"

printf '%s\n' "$failed_status" "$passing_status" > "$stage_status"
expect_source 'newer trusted failure overrides an earlier success on a later status page' "$final_sha" tested=false
printf '%s\n' "$passing_status" "$failed_status" > "$stage_status"
expect_source 'newer trusted success overrides an earlier failure' "$final_sha" "$pin_final"
printf '%s\n' "$(status_page "$other_actor_id" failure)" "$passing_status" > "$stage_status"
expect_source 'newer failure from the wrong poster does not override a trusted success' "$final_sha" "$pin_final"
printf '%s\n' "$passing_status" > "$stage_status"

for state in failure error pending; do
  status_page "$actor_id" "$state" > "$work/statuses-$final_sha"
  expect_source "exact receiving status ($state) cannot fall back to a passing train" \
    "$final_sha" tested=false FAIL_READ=graphql
done
printf '[]\n' > "$work/statuses-$final_sha"

expect_source 'receiving status request failure cannot fall back to a passing train' "$final_sha" error FAIL_READ="$final_sha"
expect_source 'train status request failure discards a status already received' "$final_sha" error FAIL_READ="$stage_sha"
expect_source 'GraphQL transport failure discards refs already received' "$final_sha" error FAIL_READ=graphql
printf '%s\n' "$passing_status" 'not JSON' > "$stage_status"
expect_source 'an invalid status page cannot preserve an earlier pass' "$final_sha" error
printf '%s\n' '{"message":"Not Found"}' > "$stage_status"
expect_source 'a status response must be an array' "$final_sha" error
: > "$stage_status"
expect_source 'missing status response is not equivalent to an empty status list' "$final_sha" error
printf '%s\n' "$passing_status" > "$stage_status"
jq -c '.errors = [{message: "cannot read refs"}]' <<< "$stage_page" > "$work/train-refs"
expect_source 'GraphQL errors invalidate a partial response with a matching ref' "$final_sha" error
printf '%s\n' "$stage_page" '{"data":{"repository":{"refs":{"nodes":null}}}}' > "$work/train-refs"
expect_source 'a malformed GraphQL page invalidates the matching ref on another page' "$final_sha" error
: > "$work/train-refs"
expect_source 'missing GraphQL response cannot release' "$final_sha" error
printf '%s\n' "$stage_page" > "$work/train-refs"

expect_source 'invalid status actor cannot release' "$final_sha" error \
  LEGION_FULL_SUITE_STATUS_ACTOR_ID=not-a-user-id FAIL_READ=all

printf '%s\n' "$passing_status" > "$work/statuses-$final_sha"
expect_source 'stale untested receiving SHA cannot borrow a tested tip' "$prefix_sha" tested=false
printf '[]\n' > "$work/statuses-$final_sha"
expect_source 'tested staging SHA is outside main history' "$stage_sha" '' FAIL_READ=all
expect_source 'off-main receiving ref cannot pin a tested tree' "$final_sha" '' \
  GITHUB_REF="refs/heads/$train_branch" GITHUB_EVENT_NAME=workflow_dispatch FAIL_READ=all
expect_source 'case-different receiving ref gets no production pin' "$final_sha" '' \
  GITHUB_REF=refs/heads/Main FAIL_READ=all
expect_source 'invalid receiving SHA gets no production pin' invalid error FAIL_READ=all
[[ $(git -C "$checkout" rev-parse HEAD) == "$checkout_sha" ]]

printf 'emergency fix\n' > "$history/service"
git -C "$history" commit -qam 'Emergency main push'
emergency_sha=$(git -C "$history" rev-parse HEAD)
expect_source 'main push without a full-suite pass cannot release' "$emergency_sha" tested=false GITHUB_EVENT_NAME=push
expect_source 'retry pins the tested arrival after main advances' "$final_sha" "$pin_final" GITHUB_EVENT_NAME=push

emergency_status="$work/statuses-$emergency_sha"
for state in failure error pending; do
  printf '%s\n' "$(status_page "$actor_id" "$state")" "$passing_status" | jq -cs add > "$emergency_status"
  expect_source "latest exact-SHA status ($state) cannot borrow an earlier pass" "$emergency_sha" tested=false
done
printf '%s\n' "$passing_status" > "$emergency_status"
expect_source 'trusted exact-SHA success pins the emergency main SHA without reading train refs' "$emergency_sha" \
  $'tested=true\nrelease_sha='"$emergency_sha" FAIL_READ=graphql

(
  # The merge train and final main commit have identical trees but different SHAs.
  # Only the full push run for final_sha is admissible as a GitHub receipt.
  expect_ci() {
    local label=$1 want=$2
    shift 2
    expect_source "$label" "$final_sha" "$want" \
      LEGION_FULL_SUITE_STATUS_ACTOR_ID= FAIL_READ=trusted "$@"
  }
  runs=$(jq -nc --arg repo "$GITHUB_REPOSITORY" --arg head "$final_sha" --arg tree "$stage_tree" '
    {total_count: 1, workflow_runs: [{
      id: 101, run_number: 20, run_attempt: 2, event: "push", head_branch: "main",
      head_sha: $head, head_commit: {id: $head, tree_id: $tree},
      repository: {full_name: $repo}, head_repository: {full_name: $repo},
      path: ".github/workflows/ci.yaml", status: "completed", conclusion: "success"
    }]}')
  jobs=$(jq -nc --arg head "$final_sha" '
    {total_count: 1, jobs: [{
      id: 10102, run_id: 101, run_attempt: 2, head_sha: $head, head_branch: "main",
      name: "ci", status: "completed", conclusion: "success"
    }]}')
  run_fixture="$work/ci-runs"
  job_fixture="$work/ci-jobs-101-2"
  jq -c '.jobs[0] |= (.id = 10101 | .run_attempt = 1)' <<< "$jobs" > "$work/ci-jobs-101-1"
  printf '%s\n' "$jobs" > "$job_fixture"

  jq -c '{action: "completed", workflow_run: .workflow_runs[0]}' <<< "$runs" > "$work/ci-event.json"
  printf '%s\n' "$passing_status" > "$work/statuses-$final_sha"
  expect_ci 'no configured poster cannot accept even a success status or a CI completion cue alone' \
    tested=false GITHUB_EVENT_NAME=workflow_run GITHUB_EVENT_PATH="$work/ci-event.json"

  printf '%s\n' "$runs" > "$run_fixture"
  expect_ci 'the completed latest main push attempt releases without a configured poster' "$pin_final" \
    GITHUB_EVENT_NAME=workflow_run
  expect_ci 'a receiving push can use its exact CI receipt' "$pin_final" GITHUB_EVENT_NAME=push
  expect_source 'an invalid poster configuration cannot release even with a passing CI receipt' \
    "$final_sha" error LEGION_FULL_SUITE_STATUS_ACTOR_ID=invalid FAIL_READ=all
  for state in failure error pending; do
    status_page "$actor_id" "$state" > "$work/statuses-$final_sha"
    expect_source "trusted receiving status ($state) blocks a passing CI receipt" "$final_sha" tested=false
  done
  expect_source 'a failed trusted-status read cannot fall back to a passing CI receipt' \
    "$final_sha" error FAIL_READ="$final_sha"
  status_page "$other_actor_id" failure > "$work/statuses-$final_sha"
  printf '%s\n' "$failed_status" > "$stage_status"
  expect_source 'a trusted failure on a matching train tree blocks the CI fallback' "$final_sha" tested=false
  printf '[]\n' > "$stage_status"
  expect_source 'only the configured poster can block a passing CI receipt' "$final_sha" "$pin_final"

  while IFS=';' read -r label change; do
    jq -c --arg stage "$stage_sha" --arg tree "$base_tree" ".workflow_runs[0] |= ($change)" \
      <<< "$runs" > "$run_fixture"
    expect_ci "$label cannot release" tested=false
  done <<'CASES'
pull request;.event = "pull_request"
manual CI dispatch;.event = "workflow_dispatch"
merge train CI push;.head_branch = "automation/merge-bot/group/1"
case-different branch;.head_branch = "Main"
different repository;.repository.full_name = "other/widgets"
different head repository;.head_repository.full_name = "fork/widgets"
different workflow path;.path = ".github/workflows/other.yaml"
different tree;.head_commit.tree_id = $tree
different head with the same tree;.head_sha = $stage | .head_commit.id = $stage
failed workflow;.conclusion = "failure"
pending workflow;.status = "in_progress" | .conclusion = null
skipped workflow;.conclusion = "skipped"
CASES

  printf '%s\n' "$runs" > "$run_fixture"
  while IFS=';' read -r label change; do
    jq -c --arg head "$stage_sha" ".jobs[0] |= ($change)" <<< "$jobs" > "$job_fixture"
    expect_ci "$label cannot release" tested=false
  done <<'CASES'
another successful job;.name = "report"
failed latest attempt alongside an earlier pass;.conclusion = "failure"
pending latest attempt;.status = "in_progress" | .conclusion = null
skipped latest attempt;.conclusion = "skipped"
earlier attempt in the job response;.run_attempt = 1
job from another run;.run_id = 102
job from another branch;.head_branch = "Main"
job for a different head;.head_sha = $head
CASES
  jq -c '.total_count = 2 | .jobs += [.jobs[0] | .id = 10103]' <<< "$jobs" > "$job_fixture"
  expect_ci 'ambiguous ci job cannot release' tested=false
  printf '%s\n' "$jobs" > "$job_fixture"

  # List the old success first. Neither a newer failure nor a re-run can borrow it.
  jq -c '.total_count = 2, (.total_count = 2 |
    .workflow_runs[0] |= (.id = 102 | .run_number = 21 | .conclusion = "failure"))' \
    <<< "$runs" > "$run_fixture"
  expect_ci 'a newer push run failure overrides the old success on another page' tested=false
  printf '%s\n' "$runs" > "$run_fixture"
  jq -c '.workflow_runs[0] |= (.run_attempt = 3 | .status = "in_progress" | .conclusion = null)' \
    <<< "$runs" > "$work/ci-runs-after-jobs"
  expect_ci 'a new attempt starting during the read invalidates the old success' tested=false
  mv "$work/ci-runs-after-jobs" "$work/ci-rerun"

  expect_ci 'run list transport failure discards a valid first page' error FAIL_READ=ci-runs
  expect_ci 'job list transport failure discards a valid first page' error FAIL_READ=ci-jobs-101-2
  printf '%s\n' "$runs" 'not JSON' > "$run_fixture"
  expect_ci 'a malformed run list page invalidates the earlier success' error
  jq -c '.total_count = 2' <<< "$runs" > "$run_fixture"
  expect_ci 'truncated run list cannot release' error
  jq -c 'del(.workflow_runs[0].run_attempt)' <<< "$runs" > "$run_fixture"
  expect_ci 'missing latest run attempt cannot release' error
  : > "$run_fixture"
  expect_ci 'missing run response is not an empty list' error
  printf '%s\n' "$runs" > "$run_fixture"
  printf '%s\n' "$jobs" '{"total_count":1,"jobs":null}' > "$job_fixture"
  expect_ci 'a malformed job page invalidates the earlier success' error
  jq -c '.total_count = 2' <<< "$jobs" > "$job_fixture"
  expect_ci 'truncated job list cannot release' error
  jq -c 'del(.jobs[0].run_attempt)' <<< "$jobs" > "$job_fixture"
  expect_ci 'missing job attempt cannot release' error
  : > "$job_fixture"
  expect_ci 'missing job response is not an empty list' error
)

git -C "$checkout" remote set-url origin "file://$work/missing-origin"
expect_source 'failed main fetch cannot use the cached tested tip' "$emergency_sha" error
git -C "$checkout" remote set-url origin "file://$history"
git -C "$history" update-ref refs/heads/main "$prefix_sha" "$emergency_sha"
expect_source 'an origin rollback removes a previously tested source from main' "$emergency_sha" '' FAIL_READ=all
