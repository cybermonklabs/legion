#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "::error::dispatch-browser-shard-outputs.sh takes <leg> <bep.json>" >&2
  exit 1
fi
leg=$1
bep=$2
[[ $leg =~ ^[1-9][0-9]*$ ]] || { echo "::error::invalid browser leg: $leg" >&2; exit 1; }
targets="$(dirname "$bep")/targets.txt"
label_pattern="^//packages/dispatch:e2e_full_shard_([1-9][0-9]*)$"

collect() {
  local label=$1 identity=$2 shape results shard status files failed=0
  local name uri relative source destination required
  if [ ! -s "$bep" ]; then
    echo "::error::$label ($identity): no Bazel result file at $bep" >&2
    return 1
  fi
  if ! shape=$(jq -rs --arg label "$label" '
    [.[] | select(.id.testResult.label == $label)] |
    "\(length) \(.[0].id.testResult.shard // 1) \(.[0].testResult.status // "UNKNOWN")"' "$bep"); then
    echo "::error::$label ($identity): could not read its test result from $bep" >&2
    return 1
  fi
  read -r results shard status <<< "$shape"
  if [ "$results" -eq 0 ]; then
    echo "::error::$label ($identity): $bep holds no test result for it, so it left no output" >&2
    return 1
  fi
  if [ "$results" -ne 1 ]; then
    echo "::error::$label ($identity): $bep holds $results test results for it, where a group" \
      "target has one: no Bazel shard, run or attempt beyond the first" >&2
    return 1
  fi
  if [ "$shard" != 1 ]; then
    echo "::error::$label ($identity): its one test result is Bazel shard $shard, where a group" \
      "target is not sharded" >&2
    return 1
  fi
  if ! files=$(jq -rs --arg label "$label" '
    .[] | select(.id.testResult.label == $label) | .testResult.testActionOutput[]? |
    select(.name | startswith("test.outputs/")) |
    [.name, .uri] | @tsv' "$bep"); then
    echo "::error::$label ($identity): could not read its cached test outputs from $bep" >&2
    return 1
  fi

  while IFS=$'\t' read -r name uri; do
    [ -n "$name" ] || continue
    relative=${name#test.outputs/}
    case "/$relative/" in
      */../* | */./* | *//* )
        echo "::error::$label ($identity): invalid cached output name: $name" >&2
        failed=1
        continue
        ;;
    esac
    case "$relative" in
      leg-report/blob-report/report-"$identity".zip | leg-report/rows/"$identity".txt | \
        leg-report/rows/"$identity".seconds | \
        leg-report/rows/"$identity".selection.jsonl | leg-report/rows/"$identity".ran.jsonl)
        destination="$RUNNER_TEMP/$relative"
        ;;
      leg-report/*)
        echo "::error::$label ($identity): unexpected report output $relative" >&2
        failed=1
        continue
        ;;
      dispatch-e2e-record/*)
        destination="$RUNNER_TEMP/dispatch-e2e-record/$identity/${relative#dispatch-e2e-record/}"
        ;;
      test-results/*) destination="$RUNNER_TEMP/test-results/$identity/${relative#test-results/}" ;;
      *) continue ;;
    esac
    source=${uri#file://}
    if [[ $source == *%* ]]; then
      source=$(python3 -c 'import sys, urllib.parse; sys.stdout.buffer.write(urllib.parse.unquote_to_bytes(sys.argv[1]))' "$source")
    fi
    if [[ $uri != file:///* ]] || [ ! -f "$source" ]; then
      echo "::error::$label ($identity): Bazel did not materialize $name at $source" >&2
      failed=1
      continue
    fi
    if [ -e "$destination" ]; then
      echo "::error::$label ($identity): duplicate output $relative" >&2
      failed=1
      continue
    fi
    mkdir -p "$(dirname "$destination")"
    cp -L -- "$source" "$destination" || failed=1
  done <<< "$files"

  for required in "leg-report/blob-report/report-$identity.zip" "leg-report/rows/$identity.txt" \
    "leg-report/rows/$identity.seconds" \
    "leg-report/rows/$identity.selection.jsonl" "leg-report/rows/$identity.ran.jsonl"; do
    if [ ! -f "$RUNNER_TEMP/$required" ]; then
      echo "::error::$label ($identity): missing required cached output $required" >&2
      failed=1
    elif [ ! -s "$RUNNER_TEMP/$required" ]; then
      echo "::error::$label ($identity): empty required cached output $required" >&2
      failed=1
    fi
  done
  if [ "$status" != PASSED ]; then
    echo "::error::$label ($identity): Bazel test result is $status" >&2
    failed=1
  fi
  return "$failed"
}

rm -rf "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP/test-results"

if [ ! -f "$targets" ]; then
  echo "::error::leg $leg: no label list at $targets, so the group targets it owed are unknown" >&2
  exit 1
fi
failed_all=0
labels=()
identities=()
declare -A listed=()
while IFS= read -r label || [ -n "$label" ]; do
  if [[ ! $label =~ $label_pattern ]]; then
    echo "::error::leg $leg: $targets names '$label', which is no full group target" \
      "(//packages/dispatch:e2e_full_shard_<n>)" >&2
    failed_all=1
  elif [ -n "${listed[$label]:-}" ]; then
    echo "::error::leg $leg: $targets names $label twice" >&2
    failed_all=1
  else
    listed[$label]=1
    labels+=("$label")
    identities+=("full-shard-${BASH_REMATCH[1]}")
  fi
done < "$targets"
if [ "${#labels[@]}" -eq 0 ]; then
  echo "::error::leg $leg: $targets names no full group target, so what the leg owed is unknown" >&2
  exit 1
fi
mkdir -p "$RUNNER_TEMP/leg-report/rows"
printf '%s\n' "${identities[@]}" > "$RUNNER_TEMP/leg-report/rows/shard-$leg.targets"
for entry in "${!labels[@]}"; do
  collect "${labels[$entry]}" "${identities[$entry]}" || failed_all=1
done
exit "$failed_all"
