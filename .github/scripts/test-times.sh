#!/usr/bin/env bash
# The test times that ci.yaml's targets job packs its legs by and keeps a test measured above 600 s
# off pull requests by: the artifact test-times, one file test-times.json, of the newest successful
# run of .github/workflows/test-times.yaml on main. No file in the tree holds them, so no pull
# request writes them.
#
#   test-times.sh fetch <dir>  For the targets job: writes <dir>/test-times.json and <dir>/run, the
#                              run whose artifact it is. Where it cannot (no such run, no artifact,
#                              a file that is no table), it writes neither, prints a notice saying
#                              why and exits 0: targets.py then estimates each test.
#   test-times.sh write <dir>  For test-times.yaml: writes <dir>/test-times.json, the newest table
#                              with the group runs it has not read merged in by the writer
#                              ($TEST_TIMES, a build of tools/bazelci/cmd/test-times). A group run
#                              is a successful run of ci.yaml of a merge group, of the train (a
#                              dispatch of a force-march/ branch) or of main's schedule; the newest
#                              GROUP_RUNS (5) newer than every run the table read, the newest
#                              GROUP_RUNS where there is no table yet. The pair limits, the leg
#                              limits of main's scheduled run, which runs the daily pair, are bound
#                              by the newest successful scheduled run of main newer than the runs
#                              that bound them, and by each run of PAIR_RUNS, a dispatch's list
#                              (test-times.yaml's input pair-runs). With no new run the table is
#                              written as it was. A table that exists but cannot be read fails the
#                              write, so the next one reads those runs, rather than starting over
#                              and dropping every row the new runs did not measure.
#
# Each run's measurements are its legs' artifacts bazel-bep-<job>-<leg> (ci-leg.sh), of which the
# writer reads ordinary/bep.json and, on a scheduled run, fresh/bep.json. Run from the repository's
# root with GITHUB_REPOSITORY and GH_TOKEN, a token that reads Actions.
set -euo pipefail

repo=${GITHUB_REPOSITORY:?}
GROUP_RUNS=5
# main's last commit that held the committed table, .github/ci/test-times.json. Where there is no
# earlier artifact, the first table starts from it, so a test no group run read executed keeps
# main's measurement rather than falling to the estimate, and the pair limits keep main's.
SEED_COMMIT=8a83649a4a96cfc62b37c0ec9ba92ed31b9b771a

notice() { echo "::notice::test times: $*" >&2; }

# newest_table <dir>: the newest table into <dir>/test-times.json and its run into <dir>/run.
# Returns 0 when fetched, 1 when test-times.yaml has no successful run on main, 2 when it cannot
# fetch or read one, saying why on stderr.
newest_table() {
  local dir=$1 run download
  mkdir -p "$dir"
  if ! run=$(gh api "repos/$repo/actions/workflows/test-times.yaml/runs?branch=main&status=success&per_page=10" \
    --jq "[.workflow_runs[] | select(.head_repository.full_name == \"$repo\" and (.event == \"push\" or .event == \"workflow_dispatch\"))][0].id // empty"); then
    echo "the runs of test-times.yaml could not be listed" >&2
    return 2
  fi
  if [ -z "$run" ]; then
    echo "test-times.yaml has no successful run on main" >&2
    return 1
  fi
  download=$(mktemp -d)
  if ! gh run download "$run" -R "$repo" -n test-times -D "$download"; then
    echo "the test-times artifact of run $run could not be downloaded" >&2
    return 2
  fi
  if ! jq -e '(.targets | type == "object") and (.limits | type == "object")' "$download/test-times.json" > /dev/null; then
    echo "the test-times artifact of run $run holds no table" >&2
    return 2
  fi
  mv "$download/test-times.json" "$dir/test-times.json"
  printf '%s\n' "$run" > "$dir/run"
}

fetch() {
  local dir=$1 status=0 why
  why=$(mktemp)
  newest_table "$dir" 2> "$why" || status=$?
  if [ "$status" -ne 0 ]; then
    notice "$(tail -n 1 "$why"); each selected test runs at its estimate"
    rm -f "$dir/test-times.json" "$dir/run"
  fi
  rm -f "$why"
}

# group_runs <after>: the successful group runs of ci.yaml newer than run <after>, oldest first,
# one per line as `<id> <event>`, at most GROUP_RUNS of the newest. Fails where a list fails.
group_runs() {
  local after=$1 event list all=""
  for event in merge_group workflow_dispatch schedule; do
    list=$(gh api "repos/$repo/actions/workflows/ci.yaml/runs?event=$event&status=success&per_page=100" \
      --jq ".workflow_runs[] | select(.id > $after and .head_repository.full_name == \"$repo\")
        | select(.event != \"workflow_dispatch\" or (.head_branch | startswith(\"force-march/\")))
        | select(.event != \"schedule\" or .head_branch == \"main\") | \"\(.id) \(.event)\"") || return 1
    all+=$list$'\n'
  done
  grep -v '^$' <<< "$all" | sort -n | tail -n "$GROUP_RUNS" || true
}

# measurements <dir> <id> <event>: run <id>'s run.json, its jobs where it is a scheduled run, and
# the bep.json files of its leg artifacts under <dir>/<id>. Fails where a call fails, or the run
# kept no bep.json.
measurements() {
  local dir=$1/$2 id=$2 event=$3 list artifact name zip count=0
  mkdir -p "$dir"
  gh api "repos/$repo/actions/runs/$id" > "$dir/run.json"
  if [ "$event" = schedule ]; then
    gh api --paginate "repos/$repo/actions/runs/$id/jobs?per_page=100" > "$dir/jobs.json"
  fi
  list=$(gh api --paginate "repos/$repo/actions/runs/$id/artifacts?per_page=100" \
    --jq '.artifacts[] | select((.name | startswith("bazel-bep-")) and (.expired | not)) | "\(.id) \(.name)"')
  while read -r artifact name; do
    [ -n "$artifact" ] || continue
    zip=$(mktemp)
    gh api "repos/$repo/actions/artifacts/$artifact/zip" > "$zip" < /dev/null
    mkdir -p "$dir/$name"
    # unzip exits 11 where a pattern matched nothing: a leg's artifact holds fresh/ only on a
    # scheduled run.
    unzip -q -o "$zip" ordinary/bep.json fresh/bep.json -d "$dir/$name" < /dev/null || [ $? -eq 11 ]
    rm -f "$zip"
    count=$((count + 1))
  done <<< "$list"
  if [ -z "$(find "$dir" -name bep.json -print -quit)" ]; then
    echo "test times: run $id kept no leg's bep.json in its $count bazel-bep-* artifacts" >&2
    return 1
  fi
  echo "test times: run $id ($event): $count leg artifacts" >&2
}

# jobs <dir> <id>: run <id>'s run.json and jobs.json, the legs whose times bound the pair limits.
jobs() {
  mkdir -p "$1/$2"
  gh api "repos/$repo/actions/runs/$2" > "$1/$2/run.json"
  gh api --paginate "repos/$repo/actions/runs/$2/jobs?per_page=100" > "$1/$2/jobs.json"
}

write() {
  local out=$1 work after=0 pair_after=0 status=0 candidates id event groups=() pairs=() newest pairs_given
  work=$(mktemp -d)
  mkdir -p "$out"
  newest_table "$work/previous" || status=$?
  case $status in
    0)
      cp "$work/previous/test-times.json" "$out/test-times.json"
      after=$(jq -r '[.runs.group[] | tonumber] | max // 0' "$out/test-times.json")
      pair_after=$(jq -r '[(.runs.pair[]?, .limits[].pair_runs[]?) | tonumber] | max // 0' "$out/test-times.json")
      echo "test times: the table of run $(cat "$work/previous/run") read group runs up to $after" >&2
      ;;
    1)
      echo "test times: no earlier table; main's table at $SEED_COMMIT and the newest $GROUP_RUNS group runs make the first" >&2
      gh api -H 'Accept: application/vnd.github.raw' "repos/$repo/contents/.github/ci/test-times.json?ref=$SEED_COMMIT" |
        jq '{runs: {group: [], fresh: [], ordinary: [], pair: []},
          targets: (.targets | map_values({uncached_seconds, uncached_runs,
            samples: [{run: .uncached_runs[-1], seconds: .uncached_seconds}]})),
          limits: (.limits | map_values(. + {ordinary_runs: [], pair_runs: []}))}' > "$out/test-times.json"
      ;;
    *) return 1 ;;
  esac
  candidates=$(group_runs "$after")
  while read -r id event; do
    [ -n "$id" ] || continue
    measurements "$work/runs" "$id" "$event" < /dev/null
    groups+=("$id")
  done <<< "$candidates"
  newest=$(gh api "repos/$repo/actions/workflows/ci.yaml/runs?event=schedule&branch=main&status=success&per_page=1" \
    --jq ".workflow_runs[] | select(.id > $pair_after and .head_repository.full_name == \"$repo\") | .id")
  pairs_given=${PAIR_RUNS:-}
  for id in ${pairs_given//,/ } $newest; do
    [ -e "$work/runs/$id/jobs.json" ] || jobs "$work/runs" "$id"
    pairs+=("$id")
  done
  if [ "${#groups[@]}" -eq 0 ] && [ "${#pairs[@]}" -eq 0 ]; then
    if [ "$status" -ne 0 ]; then
      echo "test times: no group run of ci.yaml to measure" >&2
      return 1
    fi
    echo "test times: no run newer than group run $after or pair run $pair_after; the table stays as it was" >&2
    return 0
  fi
  "${TEST_TIMES:?}" table --artifacts "$work/runs" \
    ${groups:+--group-runs "$(IFS=,; echo "${groups[*]}")"} \
    ${pairs:+--pair-runs "$(IFS=,; echo "${pairs[*]}")"} --out "$out/test-times.json"
}

case "${1:-}:${2:-}" in
  fetch:?*) fetch "$2" ;;
  write:?*) write "$2" ;;
  *)
    echo "usage: test-times.sh fetch|write <dir>" >&2
    exit 2
    ;;
esac
