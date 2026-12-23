#!/usr/bin/env bash


set -euo pipefail

usage() {
  echo "::error::dispatch-browser-reading-rows.sh takes the blob download's conclusion, the" \
    "blob selection's conclusion and the id of the job that calls dispatch-browser.yaml, with" \
    "the run's token in GH_TOKEN: GH_TOKEN=<token>" \
    ".github/scripts/dispatch-browser-reading-rows.sh <download conclusion>" \
    "<selection conclusion> <job>. It was given: $*"
  exit 1
}

[ "$#" -eq 3 ] && [ -n "$3" ] || usage "$@"

blobs="$RUNNER_TEMP/selected-blobs/blob-report"
counts="$RUNNER_TEMP/selected-blobs/rows"
report="$RUNNER_TEMP/report.json"
jobs="$RUNNER_TEMP/jobs.json"
downloaded=$1
selected=$2
caller=$3
if [ "$downloaded" = success ] && [ "$selected" = success ]; then
  input="read"
elif [ "$downloaded" = failure ]; then
  input=refused
elif [ "$downloaded" != success ]; then
  input=download
else
  input=selection
fi
how_ended() {
  case "$1" in
    skipped) echo "did not run (it concluded skipped)" ;;
    cancelled) echo "was cancelled before it completed (it concluded cancelled)" ;;
    failure) echo "failed" ;;
    *) echo "did not run to its end (it concluded '$1')" ;;
  esac
}
.github/scripts/dispatch-browser-run-reads.sh jobs "$jobs" "$caller"
legs=$(jq -r '.[] | select(.leg != null and .conclusion != "skipped") | .leg' "$jobs" |
  sort) || true
if [ -z "$legs" ]; then
  echo "::error::this run's jobs hold no shard, alone or layout leg, so there is nothing to" \
    "hold the merged report against"
  exit 1
fi
shard_leg='^shard-[1-9][0-9]*$'
identity_pattern='^full-shard-[1-9][0-9]*$'
manifest_fault() {
  [ "$input" = read ] || return 0
  echo "::error::$1"
  exit 1
}
declare -A named_by=()
owed=()
groups=()
while IFS= read -r leg; do
  [ -n "$leg" ] || continue
  manifest="$counts/$leg.targets"
  if [[ ! $leg =~ $shard_leg ]] || [ ! -f "$manifest" ]; then
    owed+=("$leg")
    continue
  fi
  named=0
  while IFS= read -r identity || [ -n "$identity" ]; do
    if [[ ! $identity =~ $identity_pattern ]]; then
      manifest_fault "$manifest names '$identity', which is no group's identity (full-shard-<n>)"
    elif [ -n "${named_by[$identity]:-}" ]; then
      manifest_fault "$identity is named by both ${named_by[$identity]} and $manifest, so which leg ran it is unknown"
    else
      named_by[$identity]=$manifest
      owed+=("$identity")
      groups+=("$identity")
      named=$((named + 1))
    fi
  done < "$manifest"
  if [ "$named" -eq 0 ]; then
    manifest_fault "$manifest names no group, so what $leg ran is unknown"
    owed+=("$leg")
  fi
done <<< "$legs"
if [ "$input" = read ]; then
  declare -A reported=()
  for each in "${owed[@]}"; do
    [[ $each =~ $shard_leg ]] || reported[$each]=1
  done
  shopt -s nullglob
  reports=("$blobs"/report-*.zip)
  shopt -u nullglob
  for file in "${reports[@]}"; do
    owner=${file##*/report-}
    owner=${owner%.zip}
    if [ -z "$owner" ] || [ -z "${reported[$owner]:-}" ]; then
      manifest_fault "$file is the blob report of '$owner', which no shard leg's manifest names and which is no leg this run owes, so its rows would be in the merged report and in no count"
    fi
  done
fi
legs=$(printf '%s\n' "${owed[@]}")
missing=""
printed_total=0
counted=0
unread_legs=""
line=""
{
  echo "### The rows"
  echo
  echo "| leg or group | rows its log printed | blob report |"
  echo "| --- | --- | --- |"
} >> "$GITHUB_STEP_SUMMARY"
while IFS= read -r leg; do
  [ -n "$leg" ] || continue
  printed=""
  if [[ ! $leg =~ $shard_leg ]] && [ -f "$counts/$leg.txt" ]; then
    printed=$(cat "$counts/$leg.txt")
  fi
  case "$printed" in
    '' | *[!0-9]*)
      unread_legs="${unread_legs:+$unread_legs, }$leg"
      cell="not read"
      ;;
    *)
      printed_total=$((printed_total + printed))
      counted=$((counted + 1))
      cell=$printed
      ;;
  esac
  if [[ ! $leg =~ $shard_leg ]] && [ -s "$blobs/report-$leg.zip" ]; then
    held=yes
  else
    missing="${missing:+$missing, }$leg"
    if [ "$input" = read ]; then
      held=MISSING
    else
      held="not read"
    fi
  fi
  line="$line$leg $cell, "
  echo "| $leg | $cell | $held |" >> "$GITHUB_STEP_SUMMARY"
done <<< "$legs"
merged=""
report_state=none
sum='.stats.expected + .stats.unexpected + .stats.flaky + .stats.skipped'
if [ -f "$report" ]; then
  if ! merged=$(jq "$sum" "$report"); then
    report_state=unsummed
  else
    case "$merged" in
      '' | *[!0-9]*) report_state=not_whole ;;
      *) report_state="read" ;;
    esac
  fi
fi
if [ "$report_state" = read ]; then
  if [ -z "$unread_legs" ]; then
    printed_words="$printed_total printed by the legs"
  elif [ "$counted" -eq 0 ]; then
    printed_words="no count of the legs', since this job read none of them"
  elif [ "$counted" -eq 1 ]; then
    printed_words="$printed_total printed by the 1 leg whose count this job read"
  else
    printed_words="$printed_total printed by the $counted legs whose count this job read"
  fi
  summary_line="The merged report holds $merged rows, against $printed_words."
  notice="the merged report holds $merged rows, against $printed_words (${line%, })"
else
  case "$report_state" in
    none) seen="this job has no merged report" ;;
    unsummed) seen="this job could not sum the merged report's stats" ;;
    not_whole)
      seen="the merged report's stats sum to '$merged', so this job has no whole number of rows"
      ;;
  esac
  summary_line="${seen^} to hold against the legs' counts in the table above."
  notice="$seen to hold against the legs' counts: ${line%, }"
fi
{
  echo
  echo "$summary_line"
} >> "$GITHUB_STEP_SUMMARY"
echo "::notice title=dispatch-browser rows::$notice"
case "$input" in
  refused)
    echo "::error::the download of the legs' blob reports failed, so this job read no blob" \
      "report of: $missing, and made no merged report; the step \"Download every leg's blob" \
      "report\" carries that download's own error line. This error is a failed read of the" \
      "run's artifacts, not a failed browser row."
    exit 1
    ;;
  download | selection)
    if [ "$input" = download ]; then
      step="Download every leg's blob report"
      ended=$(how_ended "$downloaded")
    else
      step="Take the newest attempt of each leg's blob report"
      ended="$(how_ended "$selected") after the download succeeded"
    fi
    said=""
    if [ -n "$missing" ]; then
      said=" This job read no blob report of: $missing, which does not say that those legs sent none."
    fi
    if [ -n "$unread_legs" ]; then
      said="$said It read no row count of: $unread_legs."
    fi
    echo "::error::the step \"$step\" $ended, so this job made no merged report: the step" \
      "\"Merge the legs' blob reports into one report\" runs only after the selection" \
      "succeeds.$said This job's log shows what stopped that step."
    exit 1
    ;;
esac
if [ -n "$missing" ]; then
  if [ -f "$report" ]; then
    said="the merged report is short of those legs' rows"
  else
    said="this job has no merged report"
  fi
  echo "::error::no blob report arrived from: $missing; $said"
  exit 1
fi
lists=0
for group in "${groups[@]}"; do
  for list in selection ran; do
    if [ ! -s "$counts/$group.$list.jsonl" ]; then
      echo "::error::$group wrote no nonempty $list row list, so what it ran cannot be read"
      lists=1
    fi
  done
done
if [ "${#groups[@]}" -gt 0 ] && [ "$lists" -eq 0 ]; then
  bun packages/dispatch/e2e/tools/leg-rows.ts "$counts" "${groups[@]}" || lists=$?
fi
if [ -n "$unread_legs" ]; then
  if [ "$report_state" = read ]; then
    comparison="the merged report's $merged rows cannot be held against the legs' counts."
  else
    comparison="this reading cannot compare the legs' row counts."
  fi
  echo "::error::every leg's blob report is present, but this job read no row count of:" \
    "$unread_legs, so $comparison" \
    "A leg's count is the N of the last \"Running N tests\" line its own log printed;" \
    "the log of each leg named here shows whether it printed one."
  exit 1
fi
case "$report_state" in
  none)
    [ "$lists" -eq 0 ] || exit 1
    exit 0
    ;;
  unsummed)
    echo "::error::jq could not sum the stats of the merged report $report (jq's own message is" \
      "above), so this reading cannot hold its rows against the legs' counts"
    exit 1
    ;;
  not_whole)
    echo "::error::the merged report's stats sum to '$merged', not a whole number of rows," \
      "so this reading cannot hold it against the legs' counts"
    exit 1
    ;;
esac
if [ "$merged" -lt "$printed_total" ]; then
  echo "::error::the merged report holds $merged rows and the legs printed" \
    "$printed_total, with every leg's blob report present:" \
    "the merge dropped rows the legs ran"
  exit 1
fi
if [ "$merged" -gt "$printed_total" ]; then
  echo "::error::the merged report holds $merged rows and the legs printed" \
    "$printed_total, with every leg's blob report present: the merged report holds rows" \
    "that no leg's log counted"
  exit 1
fi
[ "$lists" -eq 0 ] || exit 1
