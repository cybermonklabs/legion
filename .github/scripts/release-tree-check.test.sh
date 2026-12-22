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
[[ $# == 3 && $1 == api && $2 == --paginate ]]
case "$3" in
  "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=push&status=success&created=%3E%3D"*'&per_page=100')
    [[ ${FAIL_READ:-} != runs ]]
    cat "$FIXTURES/runs"
    ;;
  "repos/$GITHUB_REPOSITORY/actions/runs/10/attempts/1/jobs?per_page=100")
    [[ ${FAIL_READ:-} != jobs ]]
    cat "$FIXTURES/jobs-1"
    ;;
  "repos/$GITHUB_REPOSITORY/actions/runs/10/attempts/2/jobs?per_page=100")
    [[ ${FAIL_READ:-} != jobs ]]
    cat "$FIXTURES/jobs-2"
    ;;
  "repos/$GITHUB_REPOSITORY/actions/runs/11/attempts/1/jobs?per_page=100")
    [[ ${FAIL_READ:-} != jobs ]]
    cat "$FIXTURES/jobs-11-1"
    ;;
  *) printf 'unexpected request: %s\n' "$3" >&2; exit 2 ;;
esac
STUB
chmod +x "$work/gh"
export RELEASE_TREE_CHECK_GH="$work/gh" FIXTURES="$work" GITHUB_REPOSITORY=example/widgets
export COMMIT_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export COMMIT_TREE=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
head=cccccccccccccccccccccccccccccccccccccccc
train_branch=automation/merge-bot/group/1

run_page() {
  jq -nc --arg repo "$GITHUB_REPOSITORY" --arg branch "$1" --arg head "$2" --arg tree "$3" '
    {total_count: 1, workflow_runs: [{id: 10, run_attempt: 2, event: "push", status: "completed",
      conclusion: "success", head_branch: $branch, head_sha: $head,
      path: ".github/workflows/ci.yaml", repository: {full_name: $repo},
      head_repository: {full_name: $repo}, head_commit: {id: $head, tree_id: $tree}}]}'
}

job_page() {
  jq -nc --arg head "$1" --arg name "${2:-ci}" --arg conclusion "${3:-success}" '
    {total_count: 1, jobs: [{run_id: 10, run_attempt: 2, name: $name, head_sha: $head,
      status: "completed", conclusion: $conclusion}]}'
}

expect() {
  local label=$1 want=$2 out status=0
  shift 2
  out=$(env "$@" bash "$checker") || status=$?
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

main_run=$(run_page main "$head" "$COMMIT_TREE")
passing_job=$(job_page "$head")
empty_runs='{"total_count":0,"workflow_runs":[]}'
empty_jobs='{"total_count":0,"jobs":[]}'

reject_run() {
  jq -c ".workflow_runs[0] |= ($2)" <<< "$main_run" > "$work/runs"
  expect "$1" tested=false FAIL_READ=jobs
}

reject_job() {
  jq -c ".jobs[0] |= ($2)" <<< "$passing_job" > "$work/jobs-2"
  expect "$1" tested=false
}

# Give every rejected event the right tree, same repo and a successful job named ci.
printf '%s\n' "$passing_job" > "$work/jobs-2"
reject_run 'manual dispatch of selected labels' '
  .event = "workflow_dispatch" | .display_title = "Selected labels: //:release_tree_check_test"'
reject_run 'named train dispatch' '.event = "workflow_dispatch" | .head_branch = "automation/merge-bot/group/1"'
reject_run 'merge-group run' '.event = "merge_group"'
reject_run 'pull-request run' '.event = "pull_request"'
reject_run 'scheduled run' '.event = "schedule"'
reject_run 'case-sensitive main ref' '.head_branch = "Main"'
reject_run 'case-sensitive train ref' '.head_branch = "Automation/merge-bot/group/1"'
reject_run 'unrelated push branch' '.head_branch = "unrelated"'
reject_run 'different workflow run repository' '.repository.full_name = "other/widgets"'
reject_run 'different head repository' '.head_repository.full_name = "other/widgets"'
reject_run 'different tree' '.head_commit.tree_id = "ffffffffffffffffffffffffffffffffffffffff"'
reject_run 'failed run with successful job' '.conclusion = "failure"'
reject_run 'unfinished run' '.status = "in_progress"'

jq -c 'del(.workflow_runs[0].run_attempt)' <<< "$main_run" > "$work/runs"
expect 'run without an attempt number cannot authorize release' error

# Prove the first attempt qualifies before making it stale. The second attempt's run
# summary says success in all these job controls, so the job evidence must decide.
jq -c '.workflow_runs[0].run_attempt = 1' <<< "$main_run" > "$work/runs"
jq -c '.jobs[0].run_attempt = 1' <<< "$passing_job" > "$work/jobs-1"
expect 'first passing attempt qualifies while current' tested=true
printf '%s\n' "$main_run" > "$work/runs"
reject_job 'later attempt failed despite an earlier pass' '.conclusion = "failure"'
reject_job 'later attempt was skipped despite an earlier pass' '.conclusion = "skipped"'
reject_job 'later attempt was cancelled despite an earlier pass' '.conclusion = "cancelled"'
reject_job 'later attempt has no job conclusion' '.conclusion = null'
reject_job 'unfinished ci job' '.status = "in_progress"'
reject_job 'job response names an earlier attempt' '.run_attempt = 1'
reject_job 'job response names a later attempt' '.run_attempt = 3'
reject_job 'job for another head' '.head_sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"'
reject_job 'job for another run' '.run_id = 11'
reject_job 'old aggregate check' '.name = "ci-ok"'
reject_job 'other job' '.name = "test-selected"'
printf '%s\n' "$empty_jobs" > "$work/jobs-2"
expect 'an earlier passing attempt cannot cover an empty current attempt' tested=false

# Even a failing ci on a later page makes the verdict ambiguous.
printf '%s\n' "$passing_job" "$(job_page "$head" ci failure)" > "$work/jobs-2"
expect 'two ci jobs across pages' tested=false
jq -c '.jobs[0] |= (.run_attempt = 1 | .conclusion = "cancelled")' <<< "$passing_job" > "$work/jobs-1"
printf '%s\n' "$passing_job" > "$work/jobs-2"
expect 'later passing attempt qualifies after an earlier cancellation' tested=true
jq -c 'del(.jobs[0].run_attempt)' <<< "$passing_job" > "$work/jobs-2"
expect 'the exact attempt endpoint binds jobs without an attempt field' tested=true

# A different run can establish the same tree, but an old attempt of run 10 cannot.
jq -c '.workflow_runs += [.workflow_runs[0] | .id = 11 | .run_attempt = 1] | .total_count = 2' \
  <<< "$main_run" > "$work/runs"
jq -c '.jobs[0].conclusion = "skipped"' <<< "$passing_job" > "$work/jobs-2"
printf '%s\n' "$empty_jobs" > "$work/jobs-11-1"
expect 'neither matching run has a passing current job' tested=false
jq -c '.jobs[0] |= (.run_id = 11 | .run_attempt = 1)' <<< "$passing_job" > "$work/jobs-11-1"
expect 'a separate passing run qualifies after a skipped attempt' tested=true

printf '%s\n' "$passing_job" > "$work/jobs-2"
printf '%s\n' "$empty_runs" "$(run_page "$train_branch" "$head" "$COMMIT_TREE")" > "$work/runs"
expect 'same tree on a merge-train push on a later page' tested=true

expect 'job request failure' error FAIL_READ=jobs
expect 'run request failure' error FAIL_READ=runs
printf 'not JSON\n' > "$work/jobs-2"
expect 'invalid jobs response' error
: > "$work/jobs-2"
expect 'missing jobs response' error
printf '%s\n' "$passing_job" > "$work/jobs-2"
: > "$work/runs"
expect 'missing runs response' error
printf '%s\n' "$empty_runs" > "$work/runs"
expect 'no matching run' tested=false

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
run_page "$train_branch" "$stage_sha" "$stage_tree" > "$work/runs"
job_page "$stage_sha" > "$work/jobs-2"
jq -c '.workflow_runs[0] + {name: "CI"} |
  {action: "completed", repository: .repository, workflow_run: .}' "$work/runs" > "$work/event.json"

expect_source() (
  local label=$1 source=$2 want=$3
  shift 3
  cd "$checkout"
  expect "$label" "$want" COMMIT_SHA= COMMIT_TREE="$stage_tree" GITHUB_REF=refs/heads/main \
    GITHUB_SHA="$source" GITHUB_EVENT_NAME=workflow_run GITHUB_EVENT_PATH="$work/event.json" "$@"
)

push_payload() {
  jq -nc --arg repo "$GITHUB_REPOSITORY" --arg before "$1" --arg after "$2" '
    {ref: "refs/heads/main", before: $before, after: $after, head_commit: {id: $after},
      deleted: false, forced: false, repository: {full_name: $repo, default_branch: "main"}}'
}

expect_source 'prefix cannot use the tree from a staging completion' "$prefix_sha" tested=false

git -C "$history" checkout "$stage_sha" -- notes
git -C "$history" commit -qm 'Final docs-only squash on main'
final_sha=$(git -C "$history" rev-parse HEAD)
[[ $(git -C "$history" rev-parse 'HEAD^{tree}') == "$stage_tree" ]]
[[ $(git -C "$history" diff --name-only "$prefix_sha" "$final_sha") == notes ]]
[[ $final_sha != "$stage_sha" && $final_sha != "$checkout_sha" ]]
pin_final=$'tested=true\nrelease_sha='"$final_sha"
push_payload "$prefix_sha" "$final_sha" > "$work/final-push.json"
expect_source 'docs-only final push pins the receiving squash commit' "$final_sha" "$pin_final" \
  GITHUB_EVENT_NAME=push GITHUB_EVENT_PATH="$work/final-push.json"
expect_source 'staging cue cannot substitute its head for the receiving SHA' "$final_sha" "$pin_final"
expect_source 'stale untested receiving SHA cannot borrow a tested tip' "$prefix_sha" tested=false
expect_source 'tested staging SHA is outside main history' "$stage_sha" '' FAIL_READ=runs
expect_source 'off-main candidate gets no production pin' "$stage_sha" '' \
  GITHUB_REF="refs/heads/$train_branch" GITHUB_EVENT_NAME=workflow_dispatch FAIL_READ=runs
expect_source 'case-different receiving ref gets no production pin' "$final_sha" '' \
  GITHUB_REF=refs/heads/Main FAIL_READ=runs
expect_source 'invalid receiving SHA gets no production pin' invalid error
[[ $(git -C "$checkout" rev-parse HEAD) == "$checkout_sha" ]]

printf 'emergency fix\n' > "$history/service"
git -C "$history" commit -qam 'Emergency main push'
emergency_sha=$(git -C "$history" rev-parse HEAD)
emergency_tree=$(git -C "$history" rev-parse 'HEAD^{tree}')
push_payload "$final_sha" "$emergency_sha" > "$work/emergency-push.json"
expect_source 'main push without full CI cannot release' "$emergency_sha" tested=false \
  GITHUB_EVENT_NAME=push GITHUB_EVENT_PATH="$work/emergency-push.json"
expect_source 'retry pins the tested arrival after main advances' "$final_sha" "$pin_final" \
  GITHUB_EVENT_NAME=push GITHUB_EVENT_PATH="$work/final-push.json"

emergency_run=$(run_page main "$emergency_sha" "$emergency_tree")
job_page "$emergency_sha" > "$work/jobs-2"
jq -c '.workflow_runs[0].conclusion = "failure"' <<< "$emergency_run" > "$work/runs"
expect_source 'failed main CI cannot borrow a passing job' "$emergency_sha" tested=false
printf '%s\n' "$emergency_run" > "$work/runs"
jq -c '.jobs[0].run_attempt = 1' "$work/jobs-2" > "$work/jobs-1"
printf '%s\n' "$empty_jobs" > "$work/jobs-2"
expect_source 'successful main run cannot borrow a prior attempt' "$emergency_sha" tested=false
job_page "$emergency_sha" > "$work/jobs-2"
expect_source 'completed main push CI pins the emergency main SHA' "$emergency_sha" \
  $'tested=true\nrelease_sha='"$emergency_sha"

git -C "$checkout" remote set-url origin "file://$work/missing-origin"
expect_source 'failed main fetch cannot use the cached tested tip' "$emergency_sha" error
git -C "$checkout" remote set-url origin "file://$history"
git -C "$history" update-ref refs/heads/main "$prefix_sha" "$emergency_sha"
expect_source 'an origin rollback removes a previously tested source from main' "$emergency_sha" '' FAIL_READ=runs
