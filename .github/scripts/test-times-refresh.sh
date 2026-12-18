#!/usr/bin/env bash
# The daily refresh of the test-times table the targets job packs each leg by
# (.github/workflows/test-times-refresh.yaml runs it): measure the latest passed merge groups of
# ci.yaml with `test-times update` into a table the workflow keeps as its `test-times` artifact,
# which the targets job reads (.github/scripts/test-times-latest.sh). The table chooses no test, and
# its rows may raise a leg's limits but never lower them below the committed table's.
# why: .github/ci-notes/ci-job-targets.md#the-daily-refresh-of-the-test-times-table
#
#   test-times-refresh.sh measure <work> <tool> <measured>
#
# Lists the TEST_TIMES_RUNS (25 unless set) latest merge-group runs of ci.yaml that concluded
# success, downloads each one's run.json, ci-targets and bazel-bep-* artifacts under
# <work>/runs/<run>, and keeps of them only what `test-times update` reads: the selection and, for
# each leg, its ordinary/bep.json, its ordinary/proc-samples.jsonl and its empty-part record. A run
# whose artifacts do not download, or that <tool> update refuses alone (its evidence partial), is
# left out with a ::warning:: that names it. It then writes <work>/test-times.json: the committed
# .github/ci/test-times.json, with the rows of <measured> (the newest table the refresh wrote, or
# the committed one again where none exists) where they are newer, updated over the runs left in;
# and update's report at <work>/report.txt. An empty list, or no run left, fails.
#
# Its inputs, from the step's env: GH_TOKEN (the job's token, with actions read),
# GITHUB_REPOSITORY, TEST_TIMES_RUNS, and the JOB_TIMEOUT_MINUTES that gh-read.sh waits within. Run
# from the checkout's root. Exit codes: 0 done, 1 a failure, 2 a usage error.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

COMMITTED=.github/ci/test-times.json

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
  local work=$1 tool=$2 measured=$3 count=${TEST_TIMES_RUNS:-25} run dir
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
    if "$tool" update --runs "$run" --artifacts "$work/runs" --table "$COMMITTED" --out "$work/alone.json" \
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
  "$tool" update --runs "$(IFS=,; echo "${kept[*]}")" --artifacts "$work/runs" --table "$COMMITTED" \
    --measured "$measured" --out "$work/test-times.json" > "$work/report.txt"
  cat "$work/report.txt"
}

case ${1:-} in
  measure)
    [ "$#" -eq 4 ] || { echo "usage: $0 measure <work> <tool> <measured>" >&2; exit 2; }
    measure "$2" "$3" "$4"
    ;;
  *)
    echo "usage: $0 measure <work> <tool> <measured>" >&2
    exit 2
    ;;
esac
