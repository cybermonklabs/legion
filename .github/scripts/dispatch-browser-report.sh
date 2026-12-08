#!/usr/bin/env bash
# The report of a run's Dispatch browser targets: //packages/dispatch:e2e_report_merge, which
# ci.yaml's browser-report job and dispatch-browser.yaml's merge job run with `bazel run`.
#
#   bazel run //packages/dispatch:e2e_report_merge -- <out> <downloads>...
#
# Each <downloads> is a directory actions/download-artifact filled with results artifacts of the
# run: each artifact in a directory named for it, with its attempt as the final number.
# Packed results hold invocation directories with manifests. The nightly also reads legacy logs.
# Under them, a browser target's kept test logs hold its test.outputs/blob-report/, the blob report its
# leg wrote (.github/scripts/dispatch-browser-shard-suite.sh's header says what else is there).
# <out> is where it writes: blob-report/, the newest attempt's blob report of each target;
# report-html/ and report.json, their merge; and durations.txt, reading four's. A relative path is
# read from the directory `bazel run` was started in.
#
# The newest attempt of each target, and no other: a re-run of a run's failed jobs uploads its
# results under the next attempt's number, and a target that re-run did not run keeps the attempt
# that ran it. The attempt is the run of digits that ends the name of the directory each artifact
# is in, under its <downloads>; the target is the directory that holds its test.outputs/. Two
# directories of one target at one attempt are a failure, not a choice
# (.github/ci-notes/dispatch-browser.md#why-only-the-newest-attempt-of-each-leg-is-merged).
#
# Then it merges them into one report, prints its rows with the list reporter, reads the flake
# rate (reading two) and the row durations (reading four) into $GITHUB_STEP_SUMMARY and the log,
# and fails where the merged report holds a failed row. Where no target's blob report is there,
# because every browser target of the run was served from the cache with no outputs, it says so
# and ends: there is nothing to merge.
#
# Its first line places the pinned Bun first on PATH and @bun_deps' install in the checkout
# (//bazel/tools:with_tools, with the variables the target's env names), as a test's run-under
# command does, and runs this script again with them in place. Playwright runs through that Bun
# (`bun x`): the target holds @bun's bun alone, and no bunx.
set -euo pipefail

runfiles=${RUNFILES_DIR:-$0.runfiles}
if [ -z "${DISPATCH_BROWSER_REPORT_TOOLS:-}" ]; then
  export RUNFILES_DIR=$runfiles DISPATCH_BROWSER_REPORT_TOOLS=1
  exec "$runfiles/_main/bazel/tools/with_tools" "$0" "$@"
fi

[ "$#" -ge 2 ] || {
  echo "::error::dispatch-browser-report.sh takes the directory to write and the directories the" \
    "run's results artifacts were downloaded into: bazel run //packages/dispatch:e2e_report_merge" \
    "-- <out> <downloads>... It was given: $*" >&2
  exit 2
}
from() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "${BUILD_WORKING_DIRECTORY:-$PWD}/$1" ;;
  esac
}
out=$(from "$1")
shift
root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
scripts=$runfiles/_main/.github/scripts
mkdir -p "$out/blob-report"

declare -A taken=()       # target -> the attempt selected, as a number
declare -A taken_dir=()   # target -> the blob-report directory of that attempt
declare -A passed_over=() # target -> the other attempts, in the order they were read
declare -A validated=()   # invocation -> its manifest/report associations passed the native reader
listing=$(mktemp)
trap 'rm -f "$listing"' EXIT
for downloads in "$@"; do
  downloads=$(from "$downloads")
  [ -d "$downloads" ] || continue
  find "$downloads" -type d -path '*/test.outputs/blob-report' -print0 | LC_ALL=C sort -z > "$listing"
  while IFS= read -r -d '' blobs; do
    outputs=${blobs%/blob-report}
    target_dir=${outputs%/test.outputs}
    target=${target_dir##*/}
    invocation=${target_dir%/testlogs/*}
    if [ -f "$invocation/manifest.json" ]; then
      if [ -z "${validated[$invocation]:-}" ]; then
        "$BAZEL_CACHE" ran "$invocation" >/dev/null
        validated[$invocation]=true
      fi
      directory=${target_dir#"$invocation"/}
      target=$(jq -er --arg directory "$directory" '
        [.results[] as $result | $result.reports[]
         | select(.directory == $directory) | $result.result.label] | unique
        | if length == 1 then .[0] else error("blob report has no unique target association") end
      ' "$invocation/manifest.json")
    elif [[ "$target" =~ ^d[0-9]{6}$ ]]; then
      echo "::error::packed blob report has no invocation manifest" >&2
      exit 1
    fi
    top=${blobs#"$downloads"/}
    top=${top%%/*}
    attempt=${top##*[!0-9]}
    # Base 10 explicitly: an attempt written 08 is eight, and `$((08))` is a refusal.
    number=$((10#${attempt:-0}))
    if [ -z "${taken[$target]:-}" ]; then
      taken[$target]=$number
      taken_dir[$target]=$blobs
    elif [ "$number" -eq "${taken[$target]}" ]; then
      echo "::error::$target has two blob reports at attempt $number: ${taken_dir[$target]} and $blobs" >&2
      exit 1
    elif [ "$number" -gt "${taken[$target]}" ]; then
      passed_over[$target]="${passed_over[$target]:-}${passed_over[$target]:+, }${taken[$target]}"
      taken[$target]=$number
      taken_dir[$target]=$blobs
    else
      passed_over[$target]="${passed_over[$target]:-}${passed_over[$target]:+, }$number"
    fi
  done < "$listing"
done

if [ "${#taken[@]}" -eq 0 ]; then
  echo "No browser target's blob report is in $*: each browser target of this run was served from" \
    "the cache with no outputs, so there is no report to merge."
  exit 0
fi
archive_index=0
while IFS= read -r target; do
  for archive in "${taken_dir[$target]}"/*.zip; do
    archive_index=$((archive_index + 1))
    cp -- "$archive" "$out/blob-report/$(printf '%06d' "$archive_index").zip"
  done
  if [ -n "${passed_over[$target]:-}" ]; then
    echo "$target: attempt ${taken[$target]}, passing over attempt(s) ${passed_over[$target]}"
  else
    echo "$target: attempt ${taken[$target]}"
  fi
done <<< "$(printf '%s\n' "${!taken[@]}" | LC_ALL=C sort)"

# merge-reports exits 1 on a report holding a failed row as much as on a blob it could not read,
# so the exit alone does not say which happened: this fails here only where no report was
# written, and on a failed row below, by name.
status=0
(cd "$root/packages/dispatch" &&
  PLAYWRIGHT_HTML_OUTPUT_DIR="$out/report-html" PLAYWRIGHT_HTML_OPEN=never \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/report.json" \
    bun x playwright merge-reports --reporter=html,json,list "$out/blob-report") || status=$?
if [ ! -f "$out/report.json" ]; then
  echo "::error::merge-reports wrote no JSON report (it exited $status), so the targets' blob" \
    "reports could not be joined" >&2
  exit 1
fi

# The readings read $RUNNER_TEMP/report.json, as they did in a job's step.
export RUNNER_TEMP=$out
export GITHUB_STEP_SUMMARY=${GITHUB_STEP_SUMMARY:-/dev/null}
"$scripts/dispatch-browser-reading-flake-rate.sh"
"$scripts/dispatch-browser-reading-row-durations.sh"
unexpected=$(jq '.stats.unexpected' "$out/report.json")
if [ "$unexpected" -gt 0 ]; then
  echo "::error::the merged report holds $unexpected failed rows" >&2
  exit 1
fi
