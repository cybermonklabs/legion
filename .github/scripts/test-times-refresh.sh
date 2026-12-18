#!/usr/bin/env bash
# The daily refresh of .github/ci/test-times.json, the rows the targets job packs each leg by
# (.github/workflows/test-times-refresh.yaml runs it): measure the latest passed merge groups of
# ci.yaml with `test-times update`, and open or refresh one pull request with the rows that moved,
# so the rows follow CI without a person.
# why: .github/ci-notes/ci-job-targets.md#the-daily-refresh-of-the-test-times-table
#
#   test-times-refresh.sh measure <work> <tool>
#     Lists the TEST_TIMES_RUNS (25 unless set) latest merge-group runs of ci.yaml that concluded
#     success, downloads each one's run.json, ci-targets and bazel-bep-* artifacts under
#     <work>/runs/<run>, and keeps of them only what `test-times update` reads: the selection and,
#     for each leg, its ordinary/bep.json, its ordinary/proc-samples.jsonl and its empty-part
#     record. A run whose artifacts do not download, or that <tool> update refuses alone (its
#     evidence partial), is left out with a ::warning:: that names it. It then runs <tool> update
#     over the rest into the checkout's table, keeps update's report at <work>/report.txt, and
#     writes changed=true or changed=false to $GITHUB_OUTPUT. An empty list, or no run left, fails.
#   test-times-refresh.sh publish <work>
#     Commits the checkout's table onto the checkout's commit, pushes it to BRANCH with GH_TOKEN
#     (replacing what BRANCH held: the branch holds the latest refresh alone), and opens the pull
#     request from BRANCH to main, or rewrites the open one's body.
#
# Its inputs, from the step's env: GH_TOKEN (measure: the job's token, with actions read; publish:
# the Legion App's, with contents and pull requests write), GITHUB_REPOSITORY, GITHUB_OUTPUT,
# TEST_TIMES_RUNS, and the JOB_TIMEOUT_MINUTES that gh-read.sh waits within. Run from the
# checkout's root. Exit codes: 0 done, 1 a failure, 2 a usage error.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

TABLE=.github/ci/test-times.json
BRANCH=automation/test-times-refresh
TITLE="ci(test-times): refresh the rows from the latest passed merge groups"
# The most report lines the pull request's body quotes; the run's artifact keeps them all.
BODY_LINES=200

# prune <dir>: keep, of a run's downloaded artifacts, what test-times update reads.
prune() {
  local dir=$1 leg file keep
  for leg in "$dir"/bazel-bep-* "$dir/ci-targets"; do
    [ -d "$leg" ] || continue
    keep=$(mktemp -d "$dir/keep.XXXXXX")
    for file in selection.json ordinary/bep.json ordinary/proc-samples.jsonl empty-part; do
      if [ -e "$leg/$file" ]; then
        mkdir -p "$keep/$(dirname "$file")"
        mv "$leg/$file" "$keep/$file"
      fi
    done
    rm -rf "$leg"
    mv "$keep" "$leg"
  done
}

measure() {
  local work=$1 tool=$2 count=${TEST_TIMES_RUNS:-25} run dir changed
  local -a listed=() kept=()
  mkdir -p "$work/runs"
  gh_read gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=merge_group&status=success&per_page=$count" \
    --jq '.workflow_runs[].id' > "$work/listed"
  # The list read whole first, its last line counted with or without a newline, so that no command
  # in the loop reads the rest of it from stdin.
  mapfile -t listed < <(grep -E '^[0-9]+$' "$work/listed" || true)
  if [ "${#listed[@]}" -eq 0 ]; then
    echo "::error::UNKNOWN: GitHub listed no passed merge-group run of ci.yaml, so there is nothing to measure"
    return 1
  fi
  for run in "${listed[@]}"; do
    dir=$work/runs/$run
    mkdir -p "$dir"
    if ! gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run" > "$dir/run.json" < /dev/null ||
      ! gh_read gh run download "$run" -R "$GITHUB_REPOSITORY" -p 'bazel-bep-*' -p ci-targets -D "$dir" < /dev/null; then
      echo "::warning::run $run is left out: its record or its artifacts did not download"
      rm -rf "$dir"
      continue
    fi
    prune "$dir"
    if "$tool" update --runs "$run" --artifacts "$work/runs" --table "$TABLE" --out "$work/alone.json" \
      > /dev/null 2> "$work/alone.err" < /dev/null; then
      kept+=("$run")
    else
      echo "::warning::run $run is left out: $(tail -n 1 "$work/alone.err")"
      rm -rf "$dir"
    fi
  done
  if [ "${#kept[@]}" -eq 0 ]; then
    echo "::error::none of the ${#listed[@]} listed runs could be measured"
    return 1
  fi
  "$tool" update --runs "$(IFS=,; echo "${kept[*]}")" --artifacts "$work/runs" --table "$TABLE" > "$work/report.txt"
  cat "$work/report.txt"
  changed=true
  if git diff --quiet -- "$TABLE"; then
    changed=false
  fi
  echo "changed=$changed" >> "$GITHUB_OUTPUT"
}

publish() {
  local work=$1 number lines auth commit
  git -c user.name='github-actions[bot]' -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
    commit --quiet -m "$TITLE" -m "Written by .github/workflows/test-times-refresh.yaml: test-times update over the latest passed merge groups of ci.yaml." -- "$TABLE"
  commit=$(git rev-parse HEAD)
  # The token goes in a header, as actions/checkout sends it, never in the remote's URL or a file.
  auth=$(printf 'x-access-token:%s' "$GH_TOKEN" | base64 -w0)
  git -c "http.https://github.com/.extraheader=AUTHORIZATION: basic $auth" \
    push --quiet --force "https://github.com/$GITHUB_REPOSITORY.git" "HEAD:refs/heads/$BRANCH"
  lines=$(wc -l < "$work/report.txt")
  {
    echo "The daily refresh measured the latest passed merge groups of ci.yaml with \`test-times update\` and wrote the rows that moved by more than a quarter, the rows of tests that had none, and rows from the cache's stored executions for tests no group executed."
    echo
    echo "Run: $GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
    echo
    echo '```'
    tail -n 1 "$work/report.txt"
    head -n "$BODY_LINES" "$work/report.txt" | grep -v -F -x -- "$(tail -n 1 "$work/report.txt")" || true
    if [ "$lines" -gt "$((BODY_LINES + 1))" ]; then
      echo "... and $((lines - BODY_LINES - 1)) more lines in the run's test-times-refresh-report artifact"
    fi
    echo '```'
  } > "$work/body.md"
  number=$(gh_read gh pr list -R "$GITHUB_REPOSITORY" --head "$BRANCH" --base main --state open --json number --jq '.[0].number // empty')
  if [ -n "$number" ]; then
    gh_wait_reset gh pr edit "$number" -R "$GITHUB_REPOSITORY" --body-file "$work/body.md" > /dev/null
    echo "refreshed pull request #$number at $commit"
  else
    gh_wait_reset gh pr create -R "$GITHUB_REPOSITORY" --base main --head "$BRANCH" --title "$TITLE" --body-file "$work/body.md"
  fi
}

case ${1:-} in
  measure)
    [ "$#" -eq 3 ] || { echo "usage: $0 measure <work> <tool>" >&2; exit 2; }
    measure "$2" "$3"
    ;;
  publish)
    [ "$#" -eq 2 ] || { echo "usage: $0 publish <work>" >&2; exit 2; }
    publish "$2"
    ;;
  *)
    echo "usage: $0 measure <work> <tool> | publish <work>" >&2
    exit 2
    ;;
esac
