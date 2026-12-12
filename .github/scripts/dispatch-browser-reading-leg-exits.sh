#!/usr/bin/env bash
# Reading three of .github/actions/dispatch-browser-report/action.yml.
# In lane scope, name unsuccessful jobs beside what their own blobs hold, distinguishing a
# failed row from a job that failed outside its suite. In references scope, report caller job
# ids, names and conclusions without attributing them to the non-blocking reference selection.
#
# Takes one argument, lane or references. Reads $RUNNER_TEMP/jobs.json, which the report action
# pre-reads for readings one and three, and, in lane scope, the legs' blobs under
# $RUNNER_TEMP/selected-blobs/blob-report. Writes $RUNNER_TEMP/unhappy-jobs.tsv, a merged report
# per unhappy leg under $RUNNER_TEMP/leg-<leg>, and a list in $GITHUB_STEP_SUMMARY.
# A missing jobs snapshot warns and exits 0; the report action's jobs read names its failure.
#
# It needs no working directory of its own: the one command that does, the per-leg
# `merge-reports`, runs in a subshell that enters $GITHUB_WORKSPACE/packages/dispatch itself.
# The runner sets $RUNNER_TEMP, $GITHUB_STEP_SUMMARY and $GITHUB_WORKSPACE for every step.
#
# Run from anywhere, with $RUNNER_TEMP, $GITHUB_STEP_SUMMARY and $GITHUB_WORKSPACE set:
#   .github/scripts/dispatch-browser-reading-leg-exits.sh lane|references
set -euo pipefail

if [ "$#" -ne 1 ] || { [ "$1" != lane ] && [ "$1" != references ]; }; then
  echo "::error::dispatch-browser-reading-leg-exits.sh takes lane or references"
  exit 1
fi
scope=$1

blobs="$RUNNER_TEMP/selected-blobs/blob-report"
jobs="$RUNNER_TEMP/jobs.json"
unhappy="$RUNNER_TEMP/unhappy-jobs.tsv"
# This attempt's jobs snapshot is shared with reading one, so their attempt and leg identities
# agree even when a job was carried from an earlier attempt.
if [ ! -f "$jobs" ]; then
  echo "::warning::no jobs list, so no job conclusions; the report action's jobs read says why"
  exit 0
fi
if [ "$scope" = references ]; then
  jq -r '.[] | [.id, (.conclusion // "pending"), .name] | @tsv' "$jobs" > "$unhappy"
  {
    echo "### Caller job conclusions (not reference-selection results)"
    echo
  } >> "$GITHUB_STEP_SUMMARY"
  while IFS=$'\t' read -r id conclusion name; do
    text="caller job $id ($name): $conclusion; this conclusion does not describe the non-blocking reference selection"
    echo "- $text" >> "$GITHUB_STEP_SUMMARY"
    echo "::notice title=dispatch-browser caller job conclusions::$text"
  done < "$unhappy"
  exit 0
fi
# Every job that has concluded and did not succeed.
#
# `skipped` is left out too, and not because a skip is uninteresting: on the
# pull-request lane the alone and multiprocess jobs are skipped by their own `if:`,
# which admits only the full lane, so naming them here would report the lane working as
# designed as a leg that did not succeed. A skip that is not by design is caught where
# it matters instead: a leg's own check fails for its missing output, and its native result
# decides the caller.
# `.leg` is the name derived in the shared jobs read, not parsed again here. It is written as
# `-` when the job is no leg, never as an empty field: a tab is IFS whitespace, so an empty
# field would be swallowed and `read` would take the next one in its place. `name` stays
# last, where `read -r` lets it hold the spaces a job name carries.
jq -r '.[]
  | select(.conclusion != null and .conclusion != "success" and .conclusion != "skipped")
  | [.id, .conclusion, (.leg // "-"), .name] | @tsv' "$jobs" > "$unhappy"
{
  echo "### The legs that did not succeed"
  echo
} >> "$GITHUB_STEP_SUMMARY"
if [ ! -s "$unhappy" ]; then
  echo "Every leg of this workflow concluded success." >> "$GITHUB_STEP_SUMMARY"
  echo "::notice title=dispatch-browser leg exits::every leg of this workflow concluded success"
  exit 0
fi
while IFS="$(printf '\t')" read -r id conclusion leg name; do
  if [ "$leg" = "-" ]; then
    text="job $id ($name) ended $conclusion; it is no shard, so the merged report holds no row of it"
  elif [ ! -f "$blobs/report-$leg.zip" ]; then
    text="job $id ($name) ended $conclusion and uploaded no blob report, so the merged report holds none of its rows"
  else
    # That leg's own rows, which are its part of the merged report: the merged report
    # does not say which leg ran a row, and this leg's blob is exactly the rows it
    # contributed to it.
    work="$RUNNER_TEMP/leg-$leg"
    mkdir -p "$work/in"
    cp "$blobs/report-$leg.zip" "$work/in/"
    # `|| true`, because `merge-reports` exits 1 on a report holding a failed row,
    # which is the case this reading is looking for: under `bash -e` the bare call
    # would end the step at the first red leg, before it named any of them. What the
    # call wrote is read instead, and a call that wrote nothing is said so.
    ( cd "$GITHUB_WORKSPACE/packages/dispatch" &&
      PLAYWRIGHT_JSON_OUTPUT_NAME="$work/report.json" bunx playwright merge-reports --reporter=json "$work/in" > /dev/null ) || true
    if [ ! -f "$work/report.json" ]; then
      text="job $id ($name) ended $conclusion and its blob report could not be read, so what it ran is unknown"
    else
      failed=$(jq '.stats.unexpected' "$work/report.json")
      if [ "$failed" -eq 0 ]; then
        text="job $id ($name) ended $conclusion with no failed row in the merged report, so it died outside the suite"
      else
        text="job $id ($name) ended $conclusion with $failed failed rows in the merged report"
      fi
    fi
  fi
  echo "- $text" >> "$GITHUB_STEP_SUMMARY"
  echo "::notice title=dispatch-browser leg exits::$text"
done < "$unhappy"
