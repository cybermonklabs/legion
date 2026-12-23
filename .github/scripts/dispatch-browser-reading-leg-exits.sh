#!/usr/bin/env bash
set -euo pipefail

blobs="$RUNNER_TEMP/selected-blobs/blob-report"
rows="$RUNNER_TEMP/selected-blobs/rows"
identity_pattern='^full-shard-[1-9][0-9]*$'
jobs="$RUNNER_TEMP/jobs.json"
unhappy="$RUNNER_TEMP/unhappy-jobs.tsv"
if [ ! -f "$jobs" ]; then
  echo "::warning::no jobs list, so no leg exits; reading one above says why"
  exit 0
fi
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
  text=""
  reports=()
  if [ "$leg" = "-" ]; then
    text="job $id ($name) ended $conclusion; it is no shard, so the merged report holds no row of it"
  elif [[ $leg =~ ^shard-[1-9][0-9]*$ ]]; then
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
  elif [ -s "$blobs/report-$leg.zip" ]; then
    reports+=("$blobs/report-$leg.zip")
  else
    text="job $id ($name) ended $conclusion and uploaded no blob report, so the merged report holds none of its rows"
  fi
  if [ -z "$text" ]; then
    work=$(mktemp -d "$RUNNER_TEMP/leg-$leg.XXXXXX")
    mkdir -p "$work/in"
    cp "${reports[@]}" "$work/in/"
    ( cd "$GITHUB_WORKSPACE/packages/dispatch" &&
      PLAYWRIGHT_JSON_OUTPUT_NAME="$work/report.json" bunx playwright merge-reports --reporter=json "$work/in" > /dev/null < /dev/null ) || true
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
