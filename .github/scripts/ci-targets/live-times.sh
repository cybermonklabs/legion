#!/usr/bin/env bash
set -euo pipefail

NAME=test-times
TABLE=.github/ci/test-times.json
STAGING=automation/merge-bot/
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
