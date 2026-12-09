#!/usr/bin/env bash
# The report of a run's Dispatch browser targets: //packages/dispatch:e2e_report_merge, which
# ci.yaml's browser-report job and dispatch-browser.yaml's merge job run with `bazel run`.
#
#   bazel run //packages/dispatch:e2e_report_merge -- [--source <run id>=<dir>]... <out> <downloads>...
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
# A replacement run's browser-report reads a family of runs (Decision 36): its own <downloads>,
# and, for each --source, the downloads of the replaced run or of another validated replacement of
# it, each in a directory of that run's own (.github/scripts/ci-replacement-family.sh writes them
# and their --source lines). Then every blob report must be a packed one, whose invocation manifest
# bazel-cache ran validates, and its origin must name the run its directory was downloaded as (one
# run for all of <downloads>, which no --source names), with one head and repository across them
# all, or the step fails: no artifact of one run is read as another's, whatever its name. For each
# target it retains the newest complete attempt within each run, then takes the highest run id
# that holds the target's blob report for the selected output. Only the retained attempts from
# other runs are merged apart from that output. Pinned Playwright keeps each blob's testcase
# objects separate, so any older source's failed row fails the step too; a superseded attempt
# within that source is not judged.
#
# Then it merges them into one report, prints its rows with the list reporter, reads the flake
# rate (reading two) and the row durations (reading four) into $GITHUB_STEP_SUMMARY and the log,
# and fails where the merged report holds a failed row. Where no target's blob report is there,
# because no shard or alone target of the run ran (only those keep one: a target served from the
# cache keeps no outputs, and the embedder, multiprocess and visual targets write none there), it
# says so and ends: there is nothing to merge.
#
# Its first line places the pinned Bun first on PATH and @bun_deps' install in the checkout
# (//bazel/tools:with_tools, with the variables the target's env names), as a test's run-under
# command does, and runs this script again with them in place. Both merges run Playwright through
# that Bun (`bun x`), since the target holds the bun tool and no bunx
# (.github/ci-notes/dispatch-browser.md#the-report-of-a-runs-browser-targets).
set -euo pipefail

runfiles=${RUNFILES_DIR:-$0.runfiles}
if [ -z "${DISPATCH_BROWSER_REPORT_TOOLS:-}" ]; then
  export RUNFILES_DIR=$runfiles DISPATCH_BROWSER_REPORT_TOOLS=1
  exec "$runfiles/_main/bazel/tools/with_tools" "$0" "$@"
fi
sources=()
while [ "${1:-}" = --source ]; do
  [[ ${2:-} =~ ^[1-9][0-9]*=.+$ ]] || {
    echo "::error::dispatch-browser-report.sh takes each --source as <run id>=<dir>, not '${2:-}'" >&2
    exit 2
  }
  sources+=("$2")
  shift 2
done
[ "$#" -ge 2 ] || {
  echo "::error::dispatch-browser-report.sh takes the directory to write and the directories the" \
    "run's results artifacts were downloaded into: bazel run //packages/dispatch:e2e_report_merge" \
    "-- [--source <run id>=<dir>]... <out> <downloads>... It was given: $*" >&2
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
declare -A source_attempt=() # run:target -> the newest complete attempt within that run
declare -A source_dir=()     # run:target -> the blob-report directory of that attempt
source_keys=()              # run:target, in first-seen order
declare -A taken=()       # target -> the attempt selected, as a number
declare -A taken_run=()   # target -> the run of that attempt: 0 outside a family
declare -A taken_dir=()   # target -> the blob-report directory of that attempt
declare -A passed_over=() # target -> the other attempts, in the order they were read
declare -A validated=()   # invocation -> its manifest/report associations passed the native reader
declare -A origin_of=()   # invocation -> its origin's run, head and repository, tab-separated
older=()                  # only each other run's newest complete attempt of a passed-over target
older_names=()            # the target and run of each
self_run='' family_head='' family_repository=''
inputs=()
for downloads in "$@"; do inputs+=("=$downloads"); done
inputs+=("${sources[@]}")
listing=$(mktemp)
trap 'rm -f "$listing"' EXIT
# attempt_label <attempt> <run>: the attempt as a line names it, with its run once a --source is given.
attempt_label() {
  if [ "${#sources[@]}" -eq 0 ]; then
    printf '%s' "$1"
  else
    printf '%s of run %s' "$1" "$2"
  fi
}
# note_passed_over <target> <label>: appends an attempt label in the order it was read.
note_passed_over() {
  local target=$1 label=$2
  passed_over[$target]="${passed_over[$target]:-}${passed_over[$target]:+, }$label"
}
# copy_archives <dest> <blob-report dir>: copies each zip of the directory into <dest>, numbered on
# from archive_index, which it advances.
copy_archives() {
  local archive
  for archive in "$2"/*.zip; do
    archive_index=$((archive_index + 1))
    cp -- "$archive" "$1/$(printf '%06d' "$archive_index").zip"
  done
}
for input in "${inputs[@]}"; do
  declared=${input%%=*}
  downloads=$(from "${input#*=}")
  [ -d "$downloads" ] || continue
  find "$downloads" -type d -path '*/test.outputs/blob-report' -print0 | LC_ALL=C sort -z > "$listing"
  while IFS= read -r -d '' blobs; do
    outputs=${blobs%/blob-report}
    target_dir=${outputs%/test.outputs}
    target=${target_dir##*/}
    invocation=${target_dir%/testlogs/*}
    run=0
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
      if [ "${#sources[@]}" -gt 0 ]; then
        [ -n "${origin_of[$invocation]:-}" ] ||
          origin_of[$invocation]=$(jq -r '.origin | [.run_id, .head_sha, .repository] | @tsv' "$invocation/manifest.json")
        IFS=$'\t' read -r run origin_head origin_repository <<<"${origin_of[$invocation]}"
        if [ -z "$declared" ]; then
          [ -n "$self_run" ] || self_run=$run
          named=''
          for source in "${sources[@]}"; do [ "${source%%=*}" != "$run" ] || named=yes; done
          if [ "$run" != "$self_run" ] || [ -n "$named" ]; then
            echo "::error::$invocation, in this run's downloads, is of run $run: this run's downloads hold this run's invocations alone, of one run that no --source names" >&2
            exit 1
          fi
        elif [ "$run" != "$declared" ]; then
          echo "::error::$invocation was downloaded as run $declared's, and its invocation is of run $run: a run's download holds its own artifacts alone" >&2
          exit 1
        fi
        if [ -z "$family_head" ]; then
          family_head=$origin_head family_repository=$origin_repository
        elif [ "$origin_head" != "$family_head" ] || [ "$origin_repository" != "$family_repository" ]; then
          echo "::error::$invocation is of $origin_repository at $origin_head, and the family's other invocations are of $family_repository at $family_head" >&2
          exit 1
        fi
      fi
    elif [[ "$target" =~ ^d[0-9]{6}$ ]]; then
      echo "::error::packed blob report has no invocation manifest" >&2
      exit 1
    elif [ "${#sources[@]}" -gt 0 ]; then
      echo "::error::$blobs is no packed blob report, so the run it is of cannot be told, which a replacement's family reads" >&2
      exit 1
    fi
    top=${blobs#"$downloads"/}
    top=${top%%/*}
    attempt=${top##*[!0-9]}
    # Base 10 explicitly: an attempt written 08 is eight, and `$((08))` is a refusal.
    number=$((10#${attempt:-0}))
    label=$(attempt_label "$number" "$run")
    key=$run:$target
    if [ -n "${source_attempt[$key]:-}" ]; then
      if [ "$number" -eq "${source_attempt[$key]}" ]; then
        echo "::error::$target has two blob reports at attempt $label: ${source_dir[$key]} and $blobs" >&2
        exit 1
      elif [ "$number" -lt "${source_attempt[$key]}" ]; then
        note_passed_over "$target" "$label"
        continue
      fi
    else
      source_keys+=("$key")
    fi
    source_attempt[$key]=$number
    source_dir[$key]=$blobs
    if [ -z "${taken[$target]:-}" ]; then
      taken[$target]=$number
      taken_run[$target]=$run
      taken_dir[$target]=$blobs
    elif [ "$run" -gt "${taken_run[$target]}" ] || { [ "$run" -eq "${taken_run[$target]}" ] && [ "$number" -gt "${taken[$target]}" ]; }; then
      previous=$(attempt_label "${taken[$target]}" "${taken_run[$target]}")
      note_passed_over "$target" "$previous"
      taken[$target]=$number
      taken_run[$target]=$run
      taken_dir[$target]=$blobs
    else
      note_passed_over "$target" "$label"
    fi
  done < "$listing"
done

if [ "${#taken[@]}" -eq 0 ]; then
  echo "No browser target's blob report is in $*${sources[*]:+ or ${sources[*]}}: only a shard or" \
    "alone target that ran keeps one there (a target served from the cache keeps no outputs, and the" \
    "embedder, multiprocess and visual targets write none there), so there is no report to merge."
  exit 0
fi
# Only source winners enter the older report, after all attempts have been read. A later
# attempt of an older source replaces its earlier directory instead of retaining both.
for key in "${source_keys[@]}"; do
  run=${key%%:*}
  target=${key#*:}
  if [ "$run" -ne "${taken_run[$target]}" ]; then
    older+=("${source_dir[$key]}")
    older_names+=("$target (run $run)")
  fi
done
archive_index=0
while IFS= read -r target; do
  copy_archives "$out/blob-report" "${taken_dir[$target]}"
  taken_label=$(attempt_label "${taken[$target]}" "${taken_run[$target]}")
  if [ -n "${passed_over[$target]:-}" ]; then
    echo "$target: attempt $taken_label, passing over attempt(s) ${passed_over[$target]}"
  else
    echo "$target: attempt $taken_label"
  fi
done <<< "$(printf '%s\n' "${!taken[@]}" | LC_ALL=C sort)"

# The retained attempts from other runs, merged apart from the selected output. Playwright
# counts each blob's testcase objects separately, so any source's failed row fails the step.
older_unexpected=0
if [ "${#older[@]}" -gt 0 ]; then
  mkdir -p "$out/older-blob-report"
  archive_index=0
  for blobs in "${older[@]}"; do
    copy_archives "$out/older-blob-report" "$blobs"
  done
  (cd "$root/packages/dispatch" &&
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/older-report.json" \
      bun x playwright merge-reports --reporter=json "$out/older-blob-report") > /dev/null || true
  if [ ! -f "$out/older-report.json" ]; then
    echo "::error::merge-reports wrote no JSON report of the other runs' blob reports that the targets passed over (${older_names[*]}), so whether they hold a failed row is unknown" >&2
    exit 1
  fi
  older_unexpected=$(jq '.stats.unexpected' "$out/older-report.json")
fi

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
fi
if [ "$older_unexpected" -gt 0 ]; then
  echo "::error::the blob reports of other runs that a newer run's passed over (${older_names[*]}) hold $older_unexpected failed rows: a later run clears no test failure" >&2
fi
[ "$unexpected" -eq 0 ] && [ "$older_unexpected" -eq 0 ] || exit 1
