#!/usr/bin/env bash
# The BEP names every file Bazel materialized, after execution or test-result reuse alike.
# Prefer the shared action's retained first invocation when a daily run overwrites live testlogs.
# Never borrow a previous lane's RUNNER_TEMP files or a fresh comparison's live output.
#
#   dispatch-browser-shard-outputs.sh <shard> <full|pull-request|references> <bep.json>
#   dispatch-browser-shard-outputs.sh <ask-card|embedder|multiprocess> <bep.json>
#   dispatch-browser-shard-outputs.sh alone <project> <bep.json>
#
# The workflow passes --nozip_undeclared_test_outputs and --remote_download_outputs=all.
# Ask-card's native JSON remains playwright-report.json for the bazel-cache reader.
# Its e2e/test-results/ tree returns to packages/dispatch/e2e/test-results in GITHUB_WORKSPACE.
# Missing required output fails, while available diagnostics remain available for upload.
set -euo pipefail

if [ "$#" -eq 2 ]; then
  case "$1" in
    ask-card | embedder | multiprocess) ;;
    *) echo "::error::invalid browser profile: $1" >&2; exit 1 ;;
  esac
  mode=$1
  label="//packages/dispatch:e2e_${1//-/_}"
  leg=$1
  bep=$2
elif [ "$#" -eq 3 ] && [ "$1" = alone ]; then
  case "$2" in
    chromium-alone | chromium-bus | firefox-alone | webkit-alone) ;;
    *) echo "::error::invalid alone project: $2" >&2; exit 1 ;;
  esac
  mode=alone
  project=$2
  label="//packages/dispatch:e2e_${project//-/_}"
  leg=$project
  bep=$3
elif [ "$#" -eq 3 ]; then
  mode=shard
  shard=$1
  lane=$2
  bep=$3
  case "$shard" in [1-6]) ;; *) echo "::error::invalid browser shard: $shard" >&2; exit 1 ;; esac
  case "$lane" in full | pull-request | references) ;; *) echo "::error::invalid browser lane: $lane" >&2; exit 1 ;; esac
  label="//packages/dispatch:e2e_${lane//-/_}_shard_$shard"
  leg="shard-$shard"
else
  echo "::error::expected a shard/lane, alone/project or host profile and its BEP path" >&2
  exit 1
fi
targetdir="packages/dispatch/${label##*:}"

# A later lane or failed invocation must not upload a previous invocation's restored files.
if [ "$mode" = shard ]; then
  rm -rf "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP/test-results"
else
  if [[ ${GITHUB_WORKSPACE:-} != /* ]]; then
    echo "::error::$label ($leg): restoration requires an absolute GITHUB_WORKSPACE" >&2
    exit 1
  fi
  rm -rf -- "$RUNNER_TEMP/playwright-report.json" "$GITHUB_WORKSPACE/packages/dispatch/e2e/test-results"
  if [ "$mode" = alone ]; then
    rm -rf -- "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record"
  fi
fi
if [ ! -s "$bep" ]; then
  echo "::error::$label ($leg): no Bazel result file at $bep" >&2
  exit 1
fi
retained="$(dirname "$bep")/testlogs"
if [ -d "$(dirname "$bep")/daily" ] && [ ! -d "$retained" ]; then
  echo "::error::$label ($leg): daily comparison has no retained first-invocation test outputs" >&2
  exit 1
fi
files=$(mktemp)
trap 'rm -f -- "$files"' EXIT
if ! jq -ces --arg label "$label" '
  [.[] | select(.id.testResult.label == $label)] |
  if length != 1 then error("expected one test result for " + $label)
  else .[0].testResult.testActionOutput as $outputs |
    ([$outputs[]? | select(.name == "test.log")] |
      if length > 1 then error("ambiguous test.log for " + $label) else .[0].uri // "" end) as $log |
    $outputs[]? | select(.name | startswith("test.outputs/")) |
    [.name, .uri, $log]
  end' "$bep" | python3 -c '
import json
import os
import sys
from urllib.parse import unquote_to_bytes, urlsplit

def local_path(uri):
    if not isinstance(uri, str):
        return ""
    try:
        parsed = urlsplit(uri)
    except ValueError:
        return ""
    if parsed.scheme != "file" or parsed.netloc or parsed.query or parsed.fragment:
        return ""
    return os.fsdecode(unquote_to_bytes(parsed.path))

# BEP names are paths, not URIs. Decode only the URIs and keep POSIX filename bytes intact.
for record in sys.stdin:
    name, uri, log = json.loads(record)
    for value in (name, local_path(uri), local_path(log)):
        if "\0" in value:
            raise ValueError("NUL in local output path")
        sys.stdout.buffer.write(os.fsencode(value) + b"\0")
' > "$files"; then
  echo "::error::$label ($leg): could not read its cached test outputs from $bep" >&2
  exit 1
fi

failed=0
while IFS= read -r -d '' name && IFS= read -r -d '' source && IFS= read -r -d '' log; do
  [ -n "$name" ] || continue
  relative=${name#test.outputs/}
  case "/$relative/" in
    */../* | */./* | *//* )
      echo "::error::$label: invalid cached output name: $name" >&2
      failed=1
      continue
      ;;
  esac
  if [ "$mode" != shard ]; then
    case "$relative" in
      playwright-report.json) destination="$RUNNER_TEMP/$relative" ;;
      e2e/test-results/*) destination="$GITHUB_WORKSPACE/packages/dispatch/$relative" ;;
      leg-report/* | dispatch-e2e-record/*)
        [ "$mode" = alone ] || continue
        destination="$RUNNER_TEMP/$relative"
        ;;
      *) continue ;;
    esac
  else
    case "$relative" in
      leg-report/* | dispatch-e2e-record/* | test-results/*) ;;
      *) continue ;;
    esac
    destination="$RUNNER_TEMP/$relative"
  fi
  if [[ $source != /* ]]; then
    echo "::error::$label ($leg): Bazel did not materialize $name at a local file URI" >&2
    failed=1
    continue
  fi
  if [ "$mode" != shard ] || [ -d "$retained" ]; then
    # The shared action snapshots this invocation before its daily fresh run can overwrite
    # Bazel's live testlogs. Every output is relative to this result's own test.log directory.
    if [[ $log != /*/testlogs/*/test.log ]]; then
      echo "::error::$label ($leg): no retained testlogs mapping for $log" >&2
      failed=1
      continue
    fi
    testdir=${log#*/testlogs/}
    testdir=${testdir%/test.log}
    case "/$testdir/" in
      */../* | */./* | *//* )
        echo "::error::$label ($leg): invalid testlogs mapping for $log" >&2
        failed=1
        continue
        ;;
    esac
    case "$testdir" in
      "$targetdir" | "$targetdir"/*) ;;
      *)
        echo "::error::$label ($leg): testlogs mapping belongs to another target: $log" >&2
        failed=1
        continue
        ;;
    esac
    if [ "$mode" != shard ] && [ "$source" != "${log%/test.log}/$name" ]; then
      echo "::error::$label ($leg): output path does not match its test.log: $name at $source" >&2
      failed=1
      continue
    fi
  fi
  if [ -d "$retained" ]; then
    source="$retained/$testdir/$name"
  fi
  if [ ! -f "$source" ]; then
    echo "::error::$label ($leg): Bazel did not materialize $name at $source" >&2
    failed=1
    continue
  fi
  mkdir -p "$(dirname "$destination")"
  cp -L -- "$source" "$destination" || failed=1
done < "$files"

if [ "$mode" = alone ]; then
  required_outputs=(
    "leg-report/blob-report/report-alone-$project.zip"
    "leg-report/rows/alone-$project.txt"
  )
elif [ "$mode" != shard ]; then
  required_outputs=(playwright-report.json)
else
  required_outputs=(
    "leg-report/blob-report/report-shard-$shard.zip"
    "leg-report/rows/shard-$shard.txt"
    dispatch-e2e-record/weed.log dispatch-e2e-record/file-store-prepared.txt
    dispatch-e2e-record/file-store-check.txt
    "leg-report/rows/shard-$shard.selection.jsonl"
    "leg-report/rows/shard-$shard.ran.jsonl"
  )
fi
for required in "${required_outputs[@]}"; do
  if [ ! -s "$RUNNER_TEMP/$required" ]; then
    echo "::error::$label ($leg): missing required cached output $required" >&2
    failed=1
  fi
done
exit "$failed"
