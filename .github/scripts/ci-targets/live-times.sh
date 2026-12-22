#!/usr/bin/env bash
# live-times.sh: the live test times, the measured test times the leg packer reads beside the
# checked-in .github/ci/test-times.json (targets.py select --times). They live out of the tree, as
# the artifact test-times of the newest run on main of .github/workflows/ci-test-times.yaml, which
# folds every group run (the merge bot's staging pushes) into them each hour, so the packer packs
# from current times and no pull request edits a shared file to keep them so.
#
#   live-times.sh fetch <file>
#       Writes the newest live table to <file>: the newest unexpired test-times artifact of a run
#       on main. Where none can be read (no run yet, an expired artifact, a failed call, an artifact
#       with no table) it writes nothing, says why in a ::notice:: line and exits 0, and the packer
#       reads the checked-in table alone: the times decide only which leg a test runs on.
#   live-times.sh fold <dir>
#       Writes <dir>/test-times.json: the newest live table, else the checked-in one, with the CI
#       runs of staging pushes that ended in the last day and that the table has not folded yet (its
#       supplemental_heads), the latest MAX_RUNS of them to end, folded in by `test-times
#       supplement`, the earliest to end first, one run at a time, so each test's row holds the last
#       folded run that executed it whole (the latest, unless a fold takes a run that ended before
#       one an earlier fold took: a backlog beyond MAX_RUNS, as on the first folds, or a retried
#       run). A run whose evidence cannot be read is named in a ::warning:: and left out; the next
#       fold tries it again.
#       Where a call to list or download the newest live table fails, it writes nothing, says so
#       in an ::error:: line and exits 1, so the workflow keeps no table and the last one stays
#       the newest: a failed call is no proof that none exists.
#
# Env: GH_TOKEN (reads this repository's Actions) and GITHUB_REPOSITORY. fold runs bazel from the
# checkout's root. Its test: live-times.test.sh.
set -euo pipefail

NAME=test-times
TABLE=.github/ci/test-times.json
STAGING=automation/merge-bot/
# A run's evidence is about 37 calls of the run's token (its run, its artifact list and one download
# for each of its 34 or so artifacts), and GitHub gives that token 1,000 calls an hour in a
# repository (more on Enterprise Cloud): 8 runs are about 300, and an hour ends 1 or 2 (34 in the
# day before 2026-12-21T04:41Z).
MAX_RUNS=8

one_line() { tr '\n' ' ' | cut -c1-300; }

fetch() {
  local out=$1 scratch picked id run created
  fetch_failed=
  scratch=$(mktemp -d)
  if ! gh api -X GET "repos/$GITHUB_REPOSITORY/actions/artifacts" -f name="$NAME" -f per_page=100 \
      > "$scratch/list.json" 2> "$scratch/err"; then
    fetch_failed=1
    echo "::notice::live test times: listing the $NAME artifacts failed ($(one_line < "$scratch/err")); the legs are packed by $TABLE alone"
  elif ! picked=$(jq -er '[.artifacts[] | select(.expired == false and .workflow_run.head_branch == "main"
                        and .workflow_run.head_repository_id == .workflow_run.repository_id)]
                        | max_by(.id) | select(. != null) | "\(.id) \(.workflow_run.id) \(.created_at)"' \
                    "$scratch/list.json" 2> /dev/null); then
    echo "::notice::live test times: no unexpired $NAME artifact of a run on main; the legs are packed by $TABLE alone"
  else
    read -r id run created <<< "$picked"
    if ! gh api "repos/$GITHUB_REPOSITORY/actions/artifacts/$id/zip" > "$scratch/table.zip" 2> "$scratch/err"; then
      fetch_failed=1
      echo "::notice::live test times: downloading artifact $id of run $run failed ($(one_line < "$scratch/err")); the legs are packed by $TABLE alone"
    elif ! python3 -c 'import sys, zipfile; sys.stdout.buffer.write(zipfile.ZipFile(sys.argv[1]).read("test-times.json"))' \
          "$scratch/table.zip" > "$scratch/test-times.json" 2> /dev/null \
        || ! jq -e '.targets | type == "object"' "$scratch/test-times.json" > /dev/null 2>&1; then
      echo "::notice::live test times: artifact $id of run $run holds no test-times.json with a targets object; the legs are packed by $TABLE alone"
    else
      mv "$scratch/test-times.json" "$out"
      echo "live test times: run $run's table of $created, $(jq '.targets | length' "$out") rows"
    fi
  fi
  rm -rf "$scratch"
}

fold() {
  local dir=$1 table scratch since id
  mkdir -p "$dir"
  table=$(cd "$dir" && pwd)/test-times.json
  scratch=$(mktemp -d)
  fetch "$table"
  if [ -n "$fetch_failed" ]; then
    echo "::error::live test times: the newest live table could not be fetched, so this fold keeps no table; the next one starts from that table again"
    rm -rf "$scratch"
    exit 1
  fi
  if [ ! -s "$table" ]; then
    cp "$TABLE" "$table"
    echo "live test times: starting from $TABLE"
  fi
  since=$(date -u -d '1 day ago' +%Y-%m-%dT%H:%M:%SZ)
  gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs" -f event=push \
    -f status=completed -f created=">=$since" -f per_page=100 \
    --jq ".workflow_runs[] | select(.head_branch | startswith(\"$STAGING\")) | [.updated_at, .id] | @tsv" \
    | sort > "$scratch/runs.tsv"
  jq -r '(.supplemental_heads // {}) | keys[]' "$table" > "$scratch/folded.txt"
  cut -f2 "$scratch/runs.tsv" | grep -vxF -f "$scratch/folded.txt" | tail -n "$MAX_RUNS" > "$scratch/unfolded.txt" || true
  # The commands in the loop read no line of the list: each takes /dev/null as its standard input.
  while read -r id; do
    mkdir -p "$scratch/runs/$id"
    if ! gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id" < /dev/null > "$scratch/runs/$id/run.json" \
        || ! gh run download "$id" -R "$GITHUB_REPOSITORY" -p 'bazel-bep-*' -p ci-targets -D "$scratch/runs/$id" < /dev/null; then
      echo "::warning::live test times: run $id's evidence could not be downloaded; it is left out"
    elif ! bazel run //tools/bazelci/cmd/test-times -- supplement --runs "$id" --artifacts "$scratch/runs" \
        --out "$table" < /dev/null; then
      echo "::warning::live test times: test-times supplement refused run $id; it is left out"
    fi
    rm -rf "${scratch:?}/runs/$id"
  done < "$scratch/unfolded.txt"
  echo "live test times: $(jq '.targets | length' "$table") rows, $(jq '.supplemental_heads // {} | length' "$table") runs folded"
  rm -rf "$scratch"
}

case ${1:-} in
  fetch) [ $# -eq 2 ] || { echo "usage: $0 fetch <file>" >&2; exit 2; }; fetch "$2" ;;
  fold) [ $# -eq 2 ] || { echo "usage: $0 fold <dir>" >&2; exit 2; }; fold "$2" ;;
  *) echo "usage: $0 fetch <file> | fold <dir>" >&2; exit 2 ;;
esac
