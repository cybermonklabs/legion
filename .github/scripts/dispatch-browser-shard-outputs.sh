#!/usr/bin/env bash
# Restore one browser shard target's cached test outputs for the existing artifact uploads.
# The BEP names every file Bazel materialized, after execution or test-result reuse alike.
# Prefer the shared action's retained first invocation when a daily run overwrites live testlogs.
# Never borrow a previous lane's RUNNER_TEMP files or a fresh comparison's live output.
#
#   dispatch-browser-shard-outputs.sh <shard> <full|pull-request> <bep.json>
#   dispatch-browser-shard-outputs.sh --targets <ci-leg> <bep.json> <id>=<label>=<shards>...
# Each id must match the runner's --target id; shards is the expected Bazel shard count.
#
# The workflow passes --nozip_undeclared_test_outputs. A cached result brings its outputs through
# setup-bazel's --remote_download_regex=.*testlogs/.* (remote-cache.sh).
# This consumer copies only this target's reports, record and traces. Missing required output
# fails by target and leg, while any available diagnostics remain available for upload.
set -euo pipefail

# A configured or direct group run records its selected labels before Bazel
# starts, so missing results cannot disappear from the report manifest.
if [ "$#" -eq 3 ] && [[ $2 = full || $2 = pull-request ]] && [ -f "$(dirname "$3")/targets.txt" ]; then
  ci_leg=$1
  bep_file=$3
  descriptors=()
  while IFS= read -r selected; do
    [[ $selected =~ ^//packages/dispatch:e2e_group_([A-Za-z0-9_]+)_s([1-9][0-9]*)$ ]] || {
      echo "::error::unexpected browser target: $selected" >&2
      exit 1
    }
    descriptors+=("${BASH_REMATCH[1]}_s${BASH_REMATCH[2]}=$selected=${BASH_REMATCH[2]}")
  done < "$(dirname "$bep_file")/targets.txt"
  [ "${#descriptors[@]}" -gt 0 ] || { echo "::error::browser target list is empty" >&2; exit 1; }
  set -- --targets "$ci_leg" "$bep_file" "${descriptors[@]}"
fi

target_mode=0
if [ "${1:-}" = --targets ]; then
  [ "$#" -ge 4 ] || { echo "::error::--targets needs a CI leg, BEP and target descriptors" >&2; exit 1; }
  target_mode=1
  ci_leg=$2
  [[ $ci_leg =~ ^[1-9][0-9]*$ ]] || { echo "::error::invalid CI leg: $ci_leg" >&2; exit 1; }
  bep=$3
  shift 3
  descriptors=("$@")
else
  if [ "$#" -ne 3 ]; then
    echo "::error::dispatch-browser-shard-outputs.sh takes <shard> <full|pull-request> <bep.json>" >&2
    exit 1
  fi
  shard=$1
  lane=$2
  bep=$3
  case "$shard" in [1-6]) ;; *) echo "::error::invalid browser shard: $shard" >&2; exit 1 ;; esac
  case "$lane" in full | pull-request) ;; *) echo "::error::invalid browser lane: $lane" >&2; exit 1 ;; esac
  label="//packages/dispatch:e2e_${lane//-/_}_shard_$shard"
fi
collect() {
local identity=$1

if [ ! -s "$bep" ]; then
  echo "::error::$label ($identity): no Bazel result file at $bep" >&2
  return 1
fi
retained="$(dirname "$bep")/testlogs"
if [ -d "$(dirname "$bep")/daily" ] && [ ! -d "$retained" ]; then
  echo "::error::$label ($identity): daily comparison has no retained first-invocation test outputs" >&2
  return 1
fi
if ! files=$(jq -ers --arg label "$label" --argjson shard "$result_shard" '
  [.[] | select(.id.testResult.label == $label and
    ($shard == 0 or .id.testResult.shard == $shard))] |
  if length != 1 then error("expected one test result for " + $label)
  else .[0].testResult.testActionOutput as $outputs |
    ([$outputs[]? | select(.name == "test.log")] |
      if length > 1 then error("ambiguous test.log for " + $label) else .[0].uri // "" end) as $log |
    $outputs[]? | select(.name | startswith("test.outputs/")) |
    [.name, .uri, $log] | @tsv
  end' "$bep"); then
  echo "::error::$label ($identity): could not read its cached test outputs from $bep" >&2
  return 1
fi

failed=0
while IFS=$'\t' read -r name uri log; do
  [ -n "$name" ] || continue
  relative=${name#test.outputs/}
  case "/$relative/" in
    */../* | */./* | *//* )
      echo "::error::$label: invalid cached output name: $name" >&2
      failed=1
      continue
      ;;
  esac
  case "$relative" in
    leg-report/* | dispatch-e2e-record/* | test-results/*) ;;
    *) continue ;;
  esac
  if [ "$target_mode" -eq 1 ]; then
    case "$relative" in
      leg-report/blob-report/report-"$identity".zip | leg-report/rows/"$identity".txt | leg-report/rows/"$identity".selection.jsonl | leg-report/rows/"$identity".ran.jsonl | dispatch-e2e-record/* | test-results/*) ;;
      *)
        echo "::error::$label ($identity): unexpected report output $relative" >&2
        failed=1
        continue
        ;;
    esac
  fi
  source=${uri#file://}
  # Bazel percent-encodes a file URI's path, such as a space in an attachment name.
  if [[ $source == *%* ]]; then
    source=$(python3 -c 'import sys, urllib.parse; sys.stdout.buffer.write(urllib.parse.unquote_to_bytes(sys.argv[1]))' "$source")
  fi
  if [ -d "$retained" ]; then
    # The shared action snapshots this invocation before its daily fresh run can overwrite
    # Bazel's live testlogs. Every output is relative to this result's own test.log directory.
    if [[ $log != file://*/testlogs/*/test.log ]]; then
      echo "::error::$label ($identity): no retained testlogs mapping for $log" >&2
      failed=1
      continue
    fi
    testdir=${log#*/testlogs/}
    testdir=${testdir%/test.log}
    source="$retained/$testdir/$name"
  fi
  if [[ $uri != file:///* ]] || [ ! -f "$source" ]; then
    echo "::error::$label ($identity): Bazel did not materialize $name at $source" >&2
    failed=1
    continue
  fi
  destination="$RUNNER_TEMP/$relative"
  if [ "$target_mode" -eq 1 ]; then
    case "$relative" in
      dispatch-e2e-record/*) destination="$RUNNER_TEMP/dispatch-e2e-record/$identity/${relative#dispatch-e2e-record/}" ;;
      test-results/*) destination="$RUNNER_TEMP/test-results/$identity/${relative#test-results/}" ;;
    esac
  fi
  if [ -e "$destination" ]; then
    echo "::error::$label ($identity): duplicate output $relative" >&2
    failed=1
    continue
  fi
  mkdir -p "$(dirname "$destination")"
  cp -L -- "$source" "$destination" || failed=1
done <<< "$files"

required_outputs=(
  "leg-report/blob-report/report-$identity.zip"
  "leg-report/rows/$identity.txt"
  "leg-report/rows/$identity.selection.jsonl"
  "leg-report/rows/$identity.ran.jsonl"
)
if [ "$target_mode" -eq 0 ]; then
  required_outputs+=(dispatch-e2e-record/weed.log dispatch-e2e-record/file-store-prepared.txt
    dispatch-e2e-record/file-store-check.txt)
fi
for required in "${required_outputs[@]}"; do
  if [ "$target_mode" -eq 1 ] && [ -f "$RUNNER_TEMP/$required" ] &&
     [ "$(cat "$RUNNER_TEMP/leg-report/rows/$identity.txt" 2>/dev/null)" = 0 ]; then
    case "$required" in
      *.selection.jsonl | *.ran.jsonl) continue ;;
    esac
  fi
  if [ ! -s "$RUNNER_TEMP/$required" ]; then
    echo "::error::$label ($identity): missing required cached output $required" >&2
    failed=1
  fi
done
if [ "$target_mode" -eq 1 ]; then
  result_status=$(jq -r --arg label "$label" --argjson shard "$result_shard" \
    'select(.id.testResult.label == $label and .id.testResult.shard == $shard) | .testResult.status // "UNKNOWN"' "$bep")
  if [ "$result_status" != PASSED ]; then
    echo "::error::$label ($identity): Bazel test result is $result_status" >&2
    failed=1
  fi
fi
return "$failed"
}

# Clear once, including when the BEP is missing, so no preceding lane can supply a report.
rm -rf "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP/test-results"

failed_all=0
if [ "$target_mode" -eq 0 ]; then
  result_shard=0
  collect "shard-$shard" || failed_all=1
else
  declare -A seen_ids=() seen_labels=()
  ids=() labels=() counts=()
  mkdir -p "$RUNNER_TEMP/leg-report/rows"
  manifest="$RUNNER_TEMP/leg-report/rows/shard-$ci_leg.targets"
  : > "$manifest"
  for descriptor in "${descriptors[@]}"; do
    id=${descriptor%%=*}
    remainder=${descriptor#*=}
    label=${remainder%=*}
    count=${remainder##*=}
    if [[ ! $id =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ || $remainder = "$descriptor" ||
          $label = "$remainder" || $label != //* || ! $count =~ ^[1-9][0-9]*$ ]] ||
       [ -n "${seen_ids[$id]:-}" ] || [ -n "${seen_labels[$label]:-}" ]; then
      echo "::error::invalid or duplicate target descriptor: $descriptor" >&2
      failed_all=1
      continue
    fi
    seen_ids[$id]=1
    seen_labels[$label]=1
    ids+=("$id")
    labels+=("$label")
    counts+=("$count")
    for ((result_shard=1; result_shard<=count; result_shard++)); do
      printf 'target-%s-shard-%s\n' "$id" "$result_shard" >> "$manifest"
    done
  done
  for ((entry=0; entry<${#ids[@]}; entry++)); do
    id=${ids[$entry]}
    label=${labels[$entry]}
    count=${counts[$entry]}
    if [ -s "$bep" ] && ! jq -es --arg label "$label" --argjson count "$count" '
      all(.[] | select(.id.testResult.label == $label);
        (.id.testResult.shard | type == "number" and . >= 1 and . <= $count))' "$bep" > /dev/null; then
      echo "::error::$label: result has an unexpected shard outside 1..$count" >&2
      failed_all=1
    fi
    for ((result_shard=1; result_shard<=count; result_shard++)); do
      collect "target-$id-shard-$result_shard" || failed_all=1
    done
  done
fi
exit "$failed_all"
