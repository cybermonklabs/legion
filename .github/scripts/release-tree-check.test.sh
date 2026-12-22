#!/usr/bin/env bash
set -euo pipefail

checker=$(dirname "${BASH_SOURCE[0]}")/release-tree-check.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

cat > "$work/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 3 && $1 == api && $2 == --paginate ]]
case "$3" in
  "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=push&"*) cat "$RUNS" ;;
  "repos/$GITHUB_REPOSITORY/actions/runs/10/attempts/2/jobs?per_page=100") cat "$JOBS" ;;
  *) printf 'unexpected request: %s\n' "$3" >&2; exit 2 ;;
esac
STUB
chmod +x "$work/gh"
export RELEASE_TREE_CHECK_GH="$work/gh" RUNS="$work/runs" JOBS="$work/jobs"
export GITHUB_REPOSITORY=example/widgets
export COMMIT_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export COMMIT_TREE=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
head=cccccccccccccccccccccccccccccccccccccccc

run_record() {
  jq -nc --arg head "$head" --arg branch "$1" --arg event "$2" \
    --arg tree "$3" --arg repo "$4" --arg conclusion "$5" '
    {workflow_runs: [{id: 10, run_attempt: 2, head_sha: $head, head_branch: $branch,
      event: $event, head_repository: {full_name: $repo}, head_commit: {tree_id: $tree},
      status: "completed", conclusion: $conclusion}]}' > "$RUNS"
}

job_record() {
  jq -nc --arg head "$1" --arg name "$2" --arg conclusion "$3" '
    {jobs: [{name: $name, head_sha: $head, status: "completed", conclusion: $conclusion}]}' > "$JOBS"
}

expect() {
  local verdict
  verdict=$(bash "$checker")
  [[ $verdict == "tested=$1" ]] || { printf '%s: wanted tested=%s, got %s\n' "$2" "$1" "$verdict" >&2; exit 1; }
  printf '%s: %s\n' "$2" "$verdict"
}

job_record "$head" ci success
for event in pull_request workflow_dispatch schedule merge_group; do
  run_record main "$event" "$COMMIT_TREE" "$GITHUB_REPOSITORY" success
  expect false "$event cannot authorize a release"
done
run_record Main push "$COMMIT_TREE" "$GITHUB_REPOSITORY" success; expect false 'branch comparison is case-sensitive'
run_record unrelated push "$COMMIT_TREE" "$GITHUB_REPOSITORY" success; expect false 'unrelated branch'
run_record main push "$COMMIT_TREE" other/widgets success; expect false 'different repository'
run_record main push ffffffffffffffffffffffffffffffffffffffff "$GITHUB_REPOSITORY" success; expect false 'earlier commit has another tree'
run_record main push "$COMMIT_TREE" "$GITHUB_REPOSITORY" failure; expect false 'failed run'
run_record main push "$COMMIT_TREE" "$GITHUB_REPOSITORY" success
job_record "$head" ci-ok success; expect false 'old aggregate check'
job_record "$head" ci failure; expect false 'failed ci job'
job_record "$COMMIT_SHA" ci success; expect false 'job tested another commit'
printf '{"jobs":[]}\n' > "$JOBS"; expect false 'no ci job on this attempt'
job_record "$head" ci success
expect true 'same tree on main'
run_record automation/merge-bot/group/1 push "$COMMIT_TREE" "$GITHUB_REPOSITORY" success
expect true 'same tree on a merge-train push'
