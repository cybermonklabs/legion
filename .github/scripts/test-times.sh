#!/usr/bin/env bash
# The test times that ci.yaml's targets job packs its legs by and keeps a test measured above 600 s
# off pull requests by: the artifact test-times, one file test-times.json, of the newest successful
# run of .github/workflows/test-times.yaml whose commit is on main and whose artifact has not
# expired. No file in the tree holds them, so no pull request writes them.
#
#   test-times.sh fetch <dir>  For the targets job: writes <dir>/test-times.json and <dir>/run, the
#                              run whose artifact it is. Where it cannot (test-times.yaml not on
#                              main yet, no such run or artifact, a file that is no table), it
#                              writes main's last committed table in their place, with the run
#                              seed-<commit>, and a notice saying why; where that cannot be
#                              read either, it writes neither, and targets.py estimates each test.
#                              It exits 0.
#   test-times.sh write <dir>  For test-times.yaml: writes <dir>/test-times.json, the newest table
#                              with the group runs it has not read (its runs.read) merged in by the
#                              writer ($TEST_TIMES, a build of tools/bazelci/cmd/test-times),
#                              whatever order they ended in, the newest GROUP_RUNS (5) of them. A
#                              group run is a successful run of ci.yaml of a merge group or of the
#                              train (a dispatch of a force-march/ branch by an account of
#                              TRAIN_ACTORS), or a scheduled run of main whatever its conclusion,
#                              of which the writer counts only the targets that passed where it
#                              failed. The pair limits, the leg limits of main's scheduled run,
#                              which runs the daily pair, are bound by the newest completed
#                              scheduled run of main newer than the runs that bound
#                              them, and by each run of main in PAIR_RUNS, a dispatch's list
#                              (test-times.yaml's input pair-runs). With no new run the table is
#                              written as it was. With no earlier table, or none whose artifact has
#                              not expired, main's last committed table starts the first. A table
#                              that exists but cannot be read fails the write, so the next one reads
#                              those runs, rather than starting over and dropping every row the new
#                              runs did not measure.
#
# Each run's measurements are its legs' artifacts bazel-bep-<job>-<leg> (ci-leg.sh), of which the
# writer reads ordinary/bep.json and, on a scheduled run, fresh/bep.json (bep.json at the root
# before #9174). Run from the repository's root with GITHUB_REPOSITORY and GH_TOKEN, a token that
# reads Actions and contents.
set -euo pipefail

repo=${GITHUB_REPOSITORY:?}
GROUP_RUNS=5
# A write reads only the group runs that started no more than this before the newest run the table
# read: a run ends after a newer one was read only while it still runs, and no run of ci.yaml runs
# for 12 hours, so an older run was read already, or its samples are older than the table's. A
# re-run counts from its own start.
LOOKBACK_SECONDS=$((12 * 3600))
# The accounts whose force-march/ dispatches ci.yaml runs as the train (its rule ALL).
TRAIN_ACTORS='["sjawhar", "sjawhar-agent[bot]"]'
# main's last committed table, which the first table starts from where there is no earlier
# artifact, or every one has expired, and which fetch packs by where it cannot read the artifact,
# so a test no group run read executed keeps main's measurement rather than falling to the
# estimate, and the pair limits keep main's.
TABLE_PATH=.github/ci/test-times.json

notice() { echo "::notice::test times: $*" >&2; }

# on_main <sha>: returns 0 where commit <sha> is on main (main is it or holds it), 1 where it is
# not, 2 where the comparison fails.
on_main() {
  local status
  status=$(gh api "repos/$repo/compare/$1...main" --jq .status) || return 2
  [ "$status" = identical ] || [ "$status" = ahead ]
}

# newest_table <dir>: the newest table into <dir>/test-times.json and its run into <dir>/run: the
# artifact test-times of the newest successful push or dispatch run of test-times.yaml, of this
# repository, whose commit is on main (a tag named main has the head_branch main too) and whose
# artifact has not expired, reading the runs a page of 100 at a time until one serves. Returns 0
# when fetched; 1 when there is no such run (test-times.yaml not on main yet, or every run's
# artifact expired); 2 when a run or an artifact cannot be listed, compared, downloaded or read,
# or when no run serves and runs were passed over for a commit not on main, so that runs at a tag
# named main cannot make a write start over from main's committed table. Says why on stderr, last.
newest_table() {
  local dir=$1 page=1 listed runs run sha live download status error off_main=()
  mkdir -p "$dir" || return 2
  error=$(mktemp) || return 2
  while :; do
    if ! runs=$(gh api "repos/$repo/actions/workflows/test-times.yaml/runs?branch=main&status=success&per_page=100&page=$page" \
      --jq "(.workflow_runs | length | tostring),
        (.workflow_runs[] | select(.head_repository.full_name == \"$repo\" and (.event == \"push\" or .event == \"workflow_dispatch\"))
          | \"\(.id) \(.head_sha)\")" 2> "$error"); then
      status=2
      grep -q 'HTTP 404' "$error" && status=1
      rm -f "$error"
      [ "$status" -eq 1 ] && echo "test-times.yaml is not on main yet" >&2 && return 1
      echo "the runs of test-times.yaml could not be listed" >&2
      return 2
    fi
    listed=$(head -n 1 <<< "$runs")
    while read -r run sha; do
      [ -n "$run" ] || continue
      status=0
      on_main "$sha" || status=$?
      if [ "$status" -eq 1 ]; then
        echo "test times: run $run of test-times.yaml is at $sha, which is not on main; it is passed over" >&2
        off_main+=("$run")
        continue
      elif [ "$status" -ne 0 ]; then
        echo "run $run of test-times.yaml could not be compared with main" >&2
        rm -f "$error"
        return 2
      fi
      if ! live=$(gh api "repos/$repo/actions/runs/$run/artifacts?name=test-times" \
        --jq '[.artifacts[] | select(.name == "test-times" and (.expired | not))] | length'); then
        echo "the artifacts of run $run could not be listed" >&2
        rm -f "$error"
        return 2
      fi
      if [ "$live" -eq 0 ]; then
        echo "test times: the test-times artifact of run $run has expired; an older run is tried" >&2
        continue
      fi
      rm -f "$error"
      download=$(mktemp -d) || return 2
      if ! gh run download "$run" -R "$repo" -n test-times -D "$download"; then
        echo "the test-times artifact of run $run could not be downloaded" >&2
        return 2
      fi
      if ! jq -e '(.targets | type == "object") and (.limits | type == "object")' "$download/test-times.json" > /dev/null; then
        echo "the test-times artifact of run $run holds no table" >&2
        return 2
      fi
      mv "$download/test-times.json" "$dir/test-times.json" && printf '%s\n' "$run" > "$dir/run" || return 2
      return 0
    done < <(tail -n +2 <<< "$runs")
    [ "$listed" -ge 100 ] || break
    page=$((page + 1))
  done
  rm -f "$error"
  if [ "${#off_main[@]}" -gt 0 ]; then
    echo "no run of test-times.yaml on main has a test-times artifact, and runs not on main were passed over: ${off_main[*]}" >&2
    return 2
  fi
  echo "test-times.yaml has no successful run on main with a test-times artifact" >&2
  return 1
}

# seed_table <file>: main's last committed table, TABLE_PATH, into <file> in the artifact's form
# (each row one sample of its last run, each family's limits with no runs), and its commit on
# stdout: the last commit on main that touched the file, or, where that commit deleted it, that
# commit's parent. Fails, writing nothing, where it cannot be read.
seed_table() {
  local touched touch parent commit error
  touched=$(gh api "repos/$repo/commits?path=$TABLE_PATH&sha=main&per_page=1" \
    --jq '.[0] // empty | "\(.sha) \(.parents[0].sha // "")"') || return 1
  read -r touch parent <<< "$touched"
  [ -n "$touch" ] || return 1
  error=$(mktemp) || return 1
  for commit in "$touch" "$parent"; do
    [ -n "$commit" ] || continue
    if gh api -H 'Accept: application/vnd.github.raw' "repos/$repo/contents/$TABLE_PATH?ref=$commit" > "$1.raw" 2> "$error"; then
      rm -f "$error"
      if ! jq '{runs: {group: [], fresh: [], ordinary: [], pair: [], unmeasured: [], read: []},
        targets: (.targets | map_values({uncached_seconds, uncached_runs,
          samples: [{run: .uncached_runs[-1], seconds: .uncached_seconds}]})),
        limits: (.limits | map_values(. + {ordinary_runs: [], pair_runs: []}))}' "$1.raw" > "$1.new"; then
        rm -f "$1.raw" "$1.new"
        return 1
      fi
      rm -f "$1.raw"
      mv "$1.new" "$1" && echo "$commit"
      return
    fi
    # Only a commit that deleted the file sends the read to its parent.
    grep -q 'HTTP 404' "$error" || break
  done
  rm -f "$1.raw" "$error"
  return 1
}

fetch() {
  local dir=$1 status=0 why reason line seed
  why=$(mktemp)
  newest_table "$dir" 2> "$why" || status=$?
  reason=$(tail -n 1 "$why")
  if [ "$status" -eq 0 ]; then
    while read -r line; do
      notice "${line#test times: }"
    done < "$why"
    rm -f "$why"
    return 0
  fi
  rm -f "$why"
  rm -f "$dir/test-times.json" "$dir/run"
  if seed=$(seed_table "$dir/test-times.json"); then
    printf 'seed-%s\n' "$seed" > "$dir/run"
    notice "$reason; main's last committed table, at $seed, packs the legs"
  else
    notice "$reason, and main's last committed table could not be read; each selected test runs at its estimate"
  fi
}

# group_runs <table>: the group runs of ci.yaml that <table> has not read (its runs.read), whatever
# order they ended in, that started no more than LOOKBACK_SECONDS before the newest run it read,
# oldest first, one per line as `<id> <event>`, at most GROUP_RUNS of the newest. A group run is a
# successful merge group's run, a successful train's (a dispatch of a force-march/ branch by an
# account of TRAIN_ACTORS), or a scheduled run of main whatever its conclusion: the daily run is
# the only run of main that runs the tests tagged merge-group-excluded, and the writer counts only
# the targets that passed in a run that did not succeed. Fails where a list fails.
group_runs() {
  local read newest started floor=0 event status list all="" filter
  read=$(jq -c '[.runs.read[]?]' "$1") || return 1
  newest=$(jq -r '[.runs.read[]? | tonumber] | max // empty' "$1") || return 1
  if [ -n "$newest" ]; then
    if started=$(gh api "repos/$repo/actions/runs/$newest" --jq '.run_started_at // .created_at'); then
      floor=$(($(date -u -d "$started" +%s) - LOOKBACK_SECONDS))
    else
      echo "test times: the start of run $newest, the newest the table read, could not be read; no run is left out for its age" >&2
    fi
  fi
  filter="$read as \$read | $TRAIN_ACTORS as \$actors | .workflow_runs[]
    | select(.head_repository.full_name == \"$repo\")
    | select(.event != \"workflow_dispatch\" or ((.head_branch | startswith(\"force-march/\"))
        and (.triggering_actor.login as \$actor | \$actors | index(\$actor))))
    | select(.event != \"schedule\" or .head_branch == \"main\")
    | select((.id | tostring) as \$id | \$read | index(\$id) | not)
    | select((.run_started_at // .created_at | fromdateiso8601) >= $floor)
    | \"\(.id) \(.event)\""
  for event in merge_group workflow_dispatch schedule; do
    status=success
    [ "$event" = schedule ] && status=completed
    list=$(gh api "repos/$repo/actions/workflows/ci.yaml/runs?event=$event&status=$status&per_page=100" --jq "$filter") || return 1
    all+=$list$'\n'
  done
  grep -v '^$' <<< "$all" | sort -n | tail -n "$GROUP_RUNS" || true
}

# measurements <dir> <id> <event>: run <id>'s run.json and the bep.json files of its leg artifacts
# under <dir>/<id>: ordinary/bep.json and fresh/bep.json, or bep.json at the artifact's root, where
# legs before #9174 kept it. Returns 0 when it holds a bep.json, 3 when the run kept none (its
# artifacts expired, or it ran no leg), 1 when a call fails.
measurements() {
  local dir=$1/$2 id=$2 event=$3 list artifact name zip count=0 status
  mkdir -p "$dir" || return 1
  gh api "repos/$repo/actions/runs/$id" > "$dir/run.json" || return 1
  list=$(gh api --paginate "repos/$repo/actions/runs/$id/artifacts?per_page=100" \
    --jq '.artifacts[] | select((.name | startswith("bazel-bep-")) and (.expired | not)) | "\(.id) \(.name)"') || return 1
  while read -r artifact name; do
    [ -n "$artifact" ] || continue
    zip=$(mktemp) || return 1
    gh api "repos/$repo/actions/artifacts/$artifact/zip" > "$zip" < /dev/null || return 1
    mkdir -p "$dir/$name" || return 1
    # unzip exits 11 where a pattern matched nothing: a leg's artifact holds fresh/ only on a
    # scheduled run, and bep.json at its root only from before #9174.
    status=0
    unzip -q -o "$zip" bep.json ordinary/bep.json fresh/bep.json -d "$dir/$name" < /dev/null || status=$?
    [ "$status" -eq 0 ] || [ "$status" -eq 11 ] || return 1
    rm -f "$zip"
    count=$((count + 1))
  done <<< "$list"
  if [ -z "$(find "$dir" -name bep.json -print -quit)" ]; then
    echo "test times: run $id ($event) kept no leg's bep.json in its $count bazel-bep-* artifacts; it is recorded as read" >&2
    return 3
  fi
  echo "test times: run $id ($event): $count leg artifacts" >&2
}

# pair_run <dir> <id>: run <id>'s run.json and jobs.json under <dir>/<id>, whose legs bound the pair
# limits. Fails for a run that is not of this repository's main, or whose commit is not on main.
pair_run() {
  local dir=$1/$2 id=$2 sha status=0
  mkdir -p "$dir" || return 1
  [ -e "$dir/run.json" ] || gh api "repos/$repo/actions/runs/$id" > "$dir/run.json" || return 1
  sha=$(jq -r --arg repo "$repo" 'select(.head_repository.full_name == $repo and .head_branch == "main") | .head_sha' "$dir/run.json") || return 1
  [ -n "$sha" ] && { on_main "$sha" || status=$?; }
  if [ -z "$sha" ] || [ "$status" -eq 1 ]; then
    echo "test times: run $id is no run of main; only a run of main bounds the pair limits" >&2
    return 1
  fi
  [ "$status" -eq 0 ] || return 1
  gh api --paginate "repos/$repo/actions/runs/$id/jobs?per_page=100" > "$dir/jobs.json" || return 1
}

write() {
  local out=$1 work pair_after=0 status=0 measured candidates id event newest seed given=()
  local groups=() unmeasured=() pairs=()
  work=$(mktemp -d)
  mkdir -p "$out"
  newest_table "$work/previous" || status=$?
  case $status in
    0)
      cp "$work/previous/test-times.json" "$out/test-times.json"
      pair_after=$(jq -r '[(.runs.pair[]?, .limits[].pair_runs[]?) | tonumber] | max // 0' "$out/test-times.json")
      echo "test times: the table of run $(cat "$work/previous/run") has read $(jq '.runs.read | length' "$out/test-times.json") runs" >&2
      ;;
    1)
      seed=$(seed_table "$out/test-times.json") || { echo "test times: main's last committed table could not be read" >&2; return 1; }
      echo "test times: no earlier table; main's last committed table, at $seed, starts the first" >&2
      ;;
    *) return 1 ;;
  esac
  candidates=$(group_runs "$out/test-times.json")
  while read -r id event; do
    [ -n "$id" ] || continue
    measured=0
    measurements "$work/runs" "$id" "$event" < /dev/null || measured=$?
    case $measured in
      0) groups+=("$id") ;;
      3) unmeasured+=("$id") ;;
      *) return 1 ;;
    esac
  done <<< "$candidates"
  IFS=, read -ra given <<< "${PAIR_RUNS:-}"
  for id in "${given[@]}"; do
    [[ $id =~ ^[0-9]+$ ]] || { echo "test times: pair-runs holds $id, which is no run id" >&2; return 1; }
    pair_run "$work/runs" "$id" || return 1
    pairs+=("$id")
  done
  newest=$(gh api "repos/$repo/actions/workflows/ci.yaml/runs?event=schedule&branch=main&status=completed&per_page=1" \
    --jq ".workflow_runs[] | select(.id > $pair_after and .head_repository.full_name == \"$repo\") | .id")
  if [ -n "$newest" ] && [[ " ${pairs[*]} " != *" $newest "* ]]; then
    pair_run "$work/runs" "$newest" || return 1
    pairs+=("$newest")
  fi
  if [ "${#groups[@]}" -eq 0 ] && [ "${#unmeasured[@]}" -eq 0 ] && [ "${#pairs[@]}" -eq 0 ]; then
    echo "test times: no run to read; the table stays as it was" >&2
    return 0
  fi
  "${TEST_TIMES:?}" table --artifacts "$work/runs" \
    ${groups:+--group-runs "$(IFS=,; echo "${groups[*]}")"} \
    ${unmeasured:+--unmeasured-runs "$(IFS=,; echo "${unmeasured[*]}")"} \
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
