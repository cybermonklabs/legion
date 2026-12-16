#!/usr/bin/env bash
# The test times ci.yaml's targets job packs its legs by: scheduling advice, never a reason a test
# runs or does not.
# A merge group's and the daily run's legs each keep the seconds their passed tests ran as an
# artifact of that run, beside its ci-targets artifact, which holds the rows its selection read
# (test-times-read.json, from targets.py) and its legs (selection.json). The next selection reads
# the newest completed such run of main whose legs all kept theirs, by its run id. No file in the
# tree holds them, so no pull request writes them, and no run reads any run but that one.
#
#   test-times.sh fetch <dir>
#       For the targets job: writes <dir>/test-times.json, the newest complete summary, and
#       <dir>/run, its run's id. Where there is none, or none can be read, it writes neither and
#       prints a notice saying why; targets.py then estimates each test. It exits 0.
#   test-times.sh leg <verdict.json> <out-dir> [--empty-part]
#       For each test leg: writes <out-dir>/test-times.json, the seconds each test of the leg's
#       verdict (bazel-cache verdict over its ordinary run) ran itself where it passed; a test the
#       cache answered, or that did not pass, gives no row. A verdict that is missing or cannot be
#       read gives no rows and a warning, since the leg kept none of what it ran; with
#       --empty-part, the leg's part held no label, so an empty summary is its whole answer and
#       nothing warns.
#
# A run's summary is the rows its selection read, each overlaid by a leg's measurement of the same
# test, so a test the run did not measure keeps its row. fetch reads a run only where every leg its
# selection.json names kept test-times-<job>-<leg>, so a cancelled leg's tests keep their rows by
# leaving the run unread. Run from the repository's root with GITHUB_REPOSITORY and GH_TOKEN, a
# token that reads Actions.
set -euo pipefail

# How many of the newest completed runs of each event fetch tries before it gives up.
CANDIDATES=10

notice() { echo "::notice::test times: $*" >&2; }

# summary <run> <dir>: run <run>'s summary into <dir>/test-times.json. Returns 1, saying why on
# stderr, where it kept no selection, or no summary of a leg its selection names, or one that
# cannot be read. Each leg is matched by its own identity, <job>-<leg>, so one leg's summary
# cannot stand in for another's.
summary() {
  local run=$1 dir=$2 download legs leg missing files status=1
  download=$(mktemp -d)
  while :; do
    if ! gh run download "$run" -R "$repo" -n ci-targets -p 'test-times-*' -D "$download" > /dev/null 2>&1; then
      echo "run $run kept no selection" >&2
      break
    fi
    if ! legs=$(jq -er '.legs | to_entries | map(.key as $job | .value | keys[] | "\($job)-\(.)") | sort | .[]' \
      "$download/ci-targets/selection.json" 2> /dev/null) || [ -z "$legs" ] ||
      [ ! -f "$download/ci-targets/test-times-read.json" ]; then
      echo "run $run kept no selection with the times it read" >&2
      break
    fi
    missing=""
    files=("$download/ci-targets/test-times-read.json")
    while read -r leg; do
      if [ -f "$download/test-times-$leg/test-times.json" ]; then
        files+=("$download/test-times-$leg/test-times.json")
      else
        missing+="$leg "
      fi
    done <<< "$legs"
    if [ -n "$missing" ]; then
      echo "run $run kept no test times for its leg(s) ${missing% }" >&2
      break
    fi
    if ! jq -s 'if all(.[]; (.targets | type) == "object") then {targets: (map(.targets) | add)} else error("no targets") end' \
      "${files[@]}" > "$dir/test-times.json" 2> /dev/null; then
      echo "run $run kept test times that are no table" >&2
      break
    fi
    status=0
    break
  done
  rm -rf "$download"
  return "$status"
}

fetch() {
  local dir=$1 runs run why
  repo=${GITHUB_REPOSITORY:?}
  mkdir -p "$dir"
  why=$(mktemp)
  # The newest completed merge groups' and scheduled runs' of main, newest first: GitHub starts a
  # merge_group run of its own queue alone, and a scheduled run of the default branch alone, so
  # neither event can be a fork's.
  if ! runs=$(for event in merge_group schedule; do
    gh api "repos/$repo/actions/workflows/ci.yaml/runs?event=$event&status=completed&per_page=$CANDIDATES" \
      --jq '.workflow_runs[].id' || exit 1
  done | sort -rn); then
    notice "the runs of ci.yaml could not be listed; each selected test runs at its estimate"
    return 0
  fi
  for run in $runs; do
    if summary "$run" "$dir" 2>> "$why"; then
      # Every newer run this passed over is named: a run whose summary is incomplete, or
      # unreadable, is a run whose measurements this selection does not have.
      [ -s "$why" ] && notice "newer runs passed over: $(paste -sd ';' "$why" | sed 's/;/; /g')"
      printf '%s\n' "$run" > "$dir/run"
      rm -f "$why"
      return 0
    fi
  done
  rm -f "$dir/test-times.json"
  notice "no completed merge group or scheduled run of main kept every leg's test times$(
    [ -s "$why" ] && printf ' (%s)' "$(paste -sd ';' "$why" | sed 's/;/; /g')"); each selected test runs at its estimate"
  rm -f "$why"
}

leg() {
  local verdict=$1 out=$2 empty=${3:-} why=
  mkdir -p "$out"
  if [ ! -f "$verdict" ]; then
    why="there is no verdict at $verdict"
  elif ! jq '{targets: ([.targets[] | select(.outcome == "PASS" and .executed_seconds > 0)
    | {key: .label, value: {uncached_seconds: ((.executed_seconds * 10 | round) / 10)}}] | from_entries)}' \
    "$verdict" > "$out/test-times.json" 2> /dev/null; then
    why="the verdict at $verdict is no judgment this reads"
  fi
  [ -z "$why" ] && return 0
  echo '{"targets": {}}' > "$out/test-times.json"
  # A validated empty part has no verdict and owes no times; any other leg that keeps none has
  # lost its measurements, and the run's summary would freeze the rows it read.
  [ "$empty" = --empty-part ] ||
    echo "::warning::test times: $why, so this leg keeps none of the times its tests ran" >&2
}

case "${1:-}:$#" in
  fetch:2) fetch "$2" ;;
  leg:3 | leg:4) leg "$2" "$3" "${4:-}" ;;
  *)
    echo "usage: test-times.sh fetch <dir> | leg <verdict.json> <out-dir> [--empty-part]" >&2
    exit 2
    ;;
esac
