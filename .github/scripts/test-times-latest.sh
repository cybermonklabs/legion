#!/usr/bin/env bash
# The test-times table a run packs its legs by: the newest one .github/workflows/test-times-refresh.yaml
# measured on main (its `test-times` artifact), else the committed .github/ci/test-times.json. The
# targets job runs it before the selection, and the refresh runs it to start from its own last
# table. The table chooses no test: either table gives the same selection. Its rows decide the
# legs' count, members and predicted seconds, and may raise a leg's limits but never lower them.
# why: .github/ci-notes/ci-job-targets.md#the-daily-refresh-of-the-test-times-table
#
#   TEST_TIMES=$(test-times-latest.sh <dir>)
#
# Downloads the artifact into <dir>, prints the path of the table chosen on stdout, and one line on
# stderr naming it: the refresh run whose table it is, or, as a ::notice::, the committed table and
# what kept the artifact out (the run list unread, no successful run on main, a download that failed,
# or a file that holds no table). It exits 0 whenever it chose a table, 2 on a usage error; a caller
# that takes the committed table on any other exit never fails for want of the artifact.
#
# Its inputs, from the step's env: GH_TOKEN (the job's token, with actions read),
# GITHUB_REPOSITORY, GITHUB_SERVER_URL, and the JOB_TIMEOUT_MINUTES that gh-read.sh waits within.
# Run from the checkout's root.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

COMMITTED=.github/ci/test-times.json
WORKFLOW=test-times-refresh.yaml
ARTIFACT=test-times

# chosen <path> <line>: the table chosen, on stdout, and the line that names it, on stderr.
chosen() {
  echo "$1"
  echo "$2" >&2
}

# committed <why>: the committed table, and why the artifact was not taken.
committed() {
  chosen "$COMMITTED" "::notice::test times: the committed $COMMITTED, since $1"
}

latest() {
  local dir=$1 run
  mkdir -p "$dir"
  if ! run=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/workflows/$WORKFLOW/runs?branch=main&status=success&per_page=1" \
    --jq '.workflow_runs[0].id // empty' < /dev/null); then
    committed "the list of $WORKFLOW's runs could not be read"
    return 0
  fi
  if ! [[ $run =~ ^[0-9]+$ ]]; then
    committed "$WORKFLOW has no successful run on main"
    return 0
  fi
  if ! gh_read gh run download "$run" -R "$GITHUB_REPOSITORY" -n "$ARTIFACT" -D "$dir" > /dev/null < /dev/null; then
    committed "the $ARTIFACT artifact of $WORKFLOW run $run did not download"
    return 0
  fi
  if ! jq -e '(.targets | type) == "object" and (.targets | length) > 0' "$dir/test-times.json" > /dev/null 2>&1; then
    committed "the $ARTIFACT artifact of $WORKFLOW run $run holds no table"
    return 0
  fi
  chosen "$dir/test-times.json" \
    "test times: the table of $WORKFLOW run $run (${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY/actions/runs/$run)"
}

[ "$#" -eq 1 ] || { echo "usage: $0 <dir>" >&2; exit 2; }
latest "$1"
