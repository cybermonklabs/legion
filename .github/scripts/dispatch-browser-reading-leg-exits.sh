#!/usr/bin/env bash
# Reading three of the merge job: the legs of this workflow that concluded anything but success,
# each named with what its own blob report holds, so that a leg which died outside the suite
# reads apart from a leg whose rows failed.
#
# Who runs it: the step "Reading three, the leg exits with no failed row" of
# .github/workflows/dispatch-browser.yaml's merge job;
# .github/ci-notes/dispatch-browser.md#why-a-leg-that-exits-red-with-no-failed-row-is-named-apart
# says why that difference is worth a reading of its own. It takes no argument: it reads
# $RUNNER_TEMP/jobs.json, which reading one wrote, and the legs' blob reports in
# $RUNNER_TEMP/selected-blobs/blob-report: an alone leg's is named for the leg, and a shard leg's
# are its groups', one for each identity (<lane>-shard-<n>) its manifest
# $RUNNER_TEMP/selected-blobs/rows/shard-<k>.targets names. A shard leg with no manifest, a
# manifest that names no group or holds a line that is no group's identity, or a group whose
# report is absent, is named as a leg whose run is unknown, and no file named for the shard leg is
# read as its report. It writes $RUNNER_TEMP/unhappy-jobs.tsv, one merged report per unhappy leg
# in a directory of its own, $RUNNER_TEMP/leg-<leg>.<random>/, and the list it adds to
# $GITHUB_STEP_SUMMARY. A run with no jobs list is a warning and exit 0 here, reading one having
# already said why there is none.
#
# It needs no working directory of its own: the one command that does, the per-leg
# `merge-reports`, runs in a subshell that enters $GITHUB_WORKSPACE/packages/dispatch itself.
# The runner sets $RUNNER_TEMP, $GITHUB_STEP_SUMMARY and $GITHUB_WORKSPACE for every step.
#
# Run from anywhere, with $RUNNER_TEMP, $GITHUB_STEP_SUMMARY and $GITHUB_WORKSPACE set:
#   .github/scripts/dispatch-browser-reading-leg-exits.sh
# CI runs it in dispatch-browser.yaml's merge job, at the step "Reading three, the leg exits with
# no failed row".
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-guard.sh"

blobs="$RUNNER_TEMP/selected-blobs/blob-report"
rows="$RUNNER_TEMP/selected-blobs/rows"
identity_pattern='^(full|pull-request)-shard-[1-9][0-9]*$'
jobs="$RUNNER_TEMP/jobs.json"
unhappy="$RUNNER_TEMP/unhappy-jobs.tsv"
# The jobs reading one read: this attempt's snapshot of each job of this workflow,
# with its id, its name, its conclusion and its leg. A job id in it is this attempt's
# id for that leg, because the attempt endpoint gives a leg carried forward from an
# earlier attempt an id of its own - job 128737742824 for `shard (1)` at attempt 6 of
# run 42468236584. That step says why the route is this attempt's. It is read here
# rather than read again so the two readings cannot disagree about which attempt ran.
if [ ! -f "$jobs" ]; then
  { printf '%s' 'no jobs list, so no leg exits; reading one above says why' | ci_log_command warning || exit "$?"; }
  exit 0
fi
# Every one of those jobs that has concluded and did not succeed. This job's own
# conclusion is still null while this step runs, so it selects itself out.
#
# `skipped` is left out too. No job of this workflow but the merge job, which runs this
# script, carries an `if:`, so no skip is by design, and one that happens is caught where it
# matters instead: reading one fails this job when a leg the run owed a blob report did not
# upload one, and the verdict step fails on an upstream result that is neither success nor
# skipped.
# `.leg` is the name derived once above, not parsed again here. It is written as `-`
# when the job is no leg, never as an empty field: a tab is IFS whitespace, so an empty
# field would be swallowed and `read` would take the next one in its place. `name` stays
# last, where `read -r` lets it hold the spaces a job name carries. jq's own error quotes the
# jobs API's text where @tsv refuses a field (a conclusion that is no string), so its standard
# error goes in a block; its standard output is the file.
ci_log_guard_stderr jq -r '.[]
  | select(.conclusion != null and .conclusion != "success" and .conclusion != "skipped")
  | [.id, .conclusion, (.leg // "-"), .name] | @tsv' "$jobs" > "$unhappy"
{
  echo "### The legs that did not succeed"
  echo
} >> "$GITHUB_STEP_SUMMARY"
if [ ! -s "$unhappy" ]; then
  echo "Every leg of this workflow concluded success." >> "$GITHUB_STEP_SUMMARY"
  { printf '%s' 'every leg of this workflow concluded success' | ci_log_command notice 'title=dispatch-browser leg exits' || exit "$?"; }
  exit 0
fi
while IFS="$(printf '\t')" read -r id conclusion leg name; do
  text=""
  reports=()
  if [ "$leg" = "-" ]; then
    text="job $id ($name) ended $conclusion; it is no shard, so the merged report holds no row of it"
  elif [[ $leg =~ ^shard-[1-9][0-9]*$ ]]; then
    # A shard leg's rows are its groups', each in the blob report its manifest names.
    manifest="$rows/$leg.targets"
    lines=0
    unnamed=0
    absent=""
    if [ -f "$manifest" ]; then
      while IFS= read -r identity || [ -n "$identity" ]; do
        lines=$((lines + 1))
        if [[ ! $identity =~ $identity_pattern ]]; then
          unnamed=1
        elif [ -s "$blobs/report-$identity.zip" ]; then
          reports+=("$blobs/report-$identity.zip")
        else
          absent="${absent:+$absent, }$identity"
        fi
      done < "$manifest"
    fi
    if [ ! -f "$manifest" ]; then
      text="job $id ($name) ended $conclusion and uploaded no manifest of the groups it ran, so what it ran is unknown"
    elif [ "$lines" -eq 0 ] || [ "$unnamed" -ne 0 ]; then
      text="job $id ($name) ended $conclusion and its manifest of the groups it ran could not be read, so what it ran is unknown"
    elif [ -n "$absent" ]; then
      text="job $id ($name) ended $conclusion and uploaded no blob report of its groups $absent, so what it ran is unknown"
    fi
  elif [[ ! $leg =~ ^alone-[a-z][a-z0-9-]*$ ]]; then
    # An alone leg is alone-<project>, a project name as dispatch-browser-target-rows.ts holds
    # browser-expected.json's projects to. Any other name came from the jobs API's job name, and
    # mktemp and cp below would quote it in their own errors, so no report is read for it.
    text="job $id ($name) ended $conclusion on a leg named neither shard-<n> nor alone-<project>, so no blob report is read as its own"
  elif [ -s "$blobs/report-$leg.zip" ]; then
    reports+=("$blobs/report-$leg.zip")
  else
    text="job $id ($name) ended $conclusion and uploaded no blob report, so the merged report holds none of its rows"
  fi
  if [ -z "$text" ]; then
    # Every report of the leg, merged into one: a shard leg's rows are those of all its groups.
    work=$(mktemp -d "$RUNNER_TEMP/leg-$leg.XXXXXX")
    mkdir -p "$work/in"
    cp "${reports[@]}" "$work/in/"
    # `|| true`, because `merge-reports` exits 1 on a report holding a failed row,
    # which is the case this reading is looking for: under `bash -e` the bare call
    # would end the step at the first red leg, before it named any of them. What the
    # call wrote is read instead, and a call that wrote nothing is said so. Its stdin is
    # /dev/null, so it cannot read the list of unhappy jobs this loop reads.
    ( cd "$GITHUB_WORKSPACE/packages/dispatch" &&
      PLAYWRIGHT_JSON_OUTPUT_NAME="$work/report.json" ci_log_guard_stderr bunx playwright merge-reports --reporter=json "$work/in" > /dev/null < /dev/null ) || true
    if [ ! -f "$work/report.json" ]; then
      text="job $id ($name) ended $conclusion and its blob report could not be read, so what it ran is unknown"
    else
      failed=$(jq '.stats.unexpected' "$work/report.json")
      if ci_log_guard_stderr [ "$failed" -eq 0 ]; then
        text="job $id ($name) ended $conclusion with no failed row in the merged report, so it died outside the suite"
      else
        text="job $id ($name) ended $conclusion with $failed failed rows in the merged report"
      fi
    fi
  fi
  echo "- $text" >> "$GITHUB_STEP_SUMMARY"
  { printf '%s' "$(ci_log_first_line <<<"$text")" | ci_log_command notice 'title=dispatch-browser leg exits' || exit "$?"; }
done < "$unhappy"
