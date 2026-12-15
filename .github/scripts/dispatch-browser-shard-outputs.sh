#!/usr/bin/env bash
# Restore the test outputs of the browser group targets one leg of the nightly's shard job ran,
# for the leg's artifact uploads.
#
#   dispatch-browser-shard-outputs.sh <leg> <full|pull-request> <bep.json>
#
# targets.txt beside <bep.json> holds the labels dispatch-browser-shard-by-name.sh recorded before
# Bazel ran, each a group target //packages/dispatch:e2e_<lane_>_shard_<n> of <lane>, where <lane_>
# is the lane with `-` read as `_`. The group's runner names its outputs with the identity
# <lane>-shard-<n>. Before it reads the BEP, this writes the leg's manifest,
# $RUNNER_TEMP/leg-report/rows/shard-<leg>.targets, one identity a line for each label, so a group
# that left nothing is still owed: the merge job's readings refuse a blob report no manifest names
# and name each identity whose report did not arrive. A label list that is missing, names no
# label, names a label twice or names a label that is no group target of <lane> fails the leg.
#
# For each label the BEP must hold exactly one test result, with no Bazel shard but the first.
# From that result it copies:
#   leg-report/blob-report/report-<identity>.zip and leg-report/rows/<identity>.txt,
#     <identity>.selection.jsonl and <identity>.ran.jsonl to $RUNNER_TEMP/leg-report/, which the
#     leg uploads for the merge job;
#   dispatch-e2e-record/* to $RUNNER_TEMP/dispatch-e2e-record/<identity>/, and test-results/* to
#     $RUNNER_TEMP/test-results/<identity>/.
# Those four leg-report files are required and not empty, except that the two lists may be empty
# where the count is 0 (a pull-request group with no @pr row). A group that starts no file store
# leaves no weed.log or file-store check, and none is required. A required file missing, an output
# the BEP names that Bazel did not materialize, a leg-report output of another identity, a second
# copy of one output, no result or more than one, and a result other than PASSED each fail the leg
# by label and identity, while every other group's outputs and every available diagnostic are
# still copied for upload.
#
# The BEP names every file Bazel materialized, after execution or test-result reuse alike.
# Prefer the shared action's retained first invocation when a daily run overwrites live testlogs.
# Never borrow a previous lane's RUNNER_TEMP files or a fresh comparison's live output.
# The workflow passes --nozip_undeclared_test_outputs. A cached result brings its outputs through
# setup-bazel's --remote_download_regex=.*testlogs/.* (remote-cache.sh).
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "::error::dispatch-browser-shard-outputs.sh takes <leg> <full|pull-request> <bep.json>" >&2
  exit 1
fi
leg=$1
lane=$2
bep=$3
[[ $leg =~ ^[1-9][0-9]*$ ]] || { echo "::error::invalid browser leg: $leg" >&2; exit 1; }
case "$lane" in full | pull-request) ;; *) echo "::error::invalid browser lane: $lane" >&2; exit 1 ;; esac
targets="$(dirname "$bep")/targets.txt"
retained="$(dirname "$bep")/testlogs"
label_pattern="^//packages/dispatch:e2e_${lane//-/_}_shard_([1-9][0-9]*)$"

# collect <label> <identity>: copy one group target's outputs, as the head says. Returns 1 on any
# failure, having copied what it could.
collect() {
  local label=$1 identity=$2 shape results shard status files failed=0
  local name uri log relative source testdir destination required count
  if [ ! -s "$bep" ]; then
    echo "::error::$label ($identity): no Bazel result file at $bep" >&2
    return 1
  fi
  if [ -d "$(dirname "$bep")/daily" ] && [ ! -d "$retained" ]; then
    echo "::error::$label ($identity): daily comparison has no retained first-invocation test outputs" >&2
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
    .[] | select(.id.testResult.label == $label) | .testResult.testActionOutput as $outputs |
    ([$outputs[]? | select(.name == "test.log")] |
      if length > 1 then error("ambiguous test.log for " + $label) else .[0].uri // "" end) as $log |
    $outputs[]? | select(.name | startswith("test.outputs/")) |
    [.name, .uri, $log] | @tsv' "$bep"); then
    echo "::error::$label ($identity): could not read its cached test outputs from $bep" >&2
    return 1
  fi

  while IFS=$'\t' read -r name uri log; do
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
    if [ -e "$destination" ]; then
      echo "::error::$label ($identity): duplicate output $relative" >&2
      failed=1
      continue
    fi
    mkdir -p "$(dirname "$destination")"
    cp -L -- "$source" "$destination" || failed=1
  done <<< "$files"

  count=$(cat "$RUNNER_TEMP/leg-report/rows/$identity.txt" 2>/dev/null || true)
  for required in "leg-report/blob-report/report-$identity.zip" "leg-report/rows/$identity.txt" \
    "leg-report/rows/$identity.selection.jsonl" "leg-report/rows/$identity.ran.jsonl"; do
    if [ ! -f "$RUNNER_TEMP/$required" ]; then
      echo "::error::$label ($identity): missing required cached output $required" >&2
      failed=1
    elif [ ! -s "$RUNNER_TEMP/$required" ] && { [[ $required != *.jsonl ]] || [ "$count" != 0 ]; }; then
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

# Clear once, including when the BEP or the label list is missing, so no preceding lane can
# supply a report.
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
    echo "::error::leg $leg: $targets names '$label', which is no $lane group target" \
      "(//packages/dispatch:e2e_${lane//-/_}_shard_<n>)" >&2
    failed_all=1
  elif [ -n "${listed[$label]:-}" ]; then
    echo "::error::leg $leg: $targets names $label twice" >&2
    failed_all=1
  else
    listed[$label]=1
    labels+=("$label")
    identities+=("$lane-shard-${BASH_REMATCH[1]}")
  fi
done < "$targets"
if [ "${#labels[@]}" -eq 0 ]; then
  echo "::error::leg $leg: $targets names no $lane group target, so what the leg owed is unknown" >&2
  exit 1
fi
mkdir -p "$RUNNER_TEMP/leg-report/rows"
printf '%s\n' "${identities[@]}" > "$RUNNER_TEMP/leg-report/rows/shard-$leg.targets"
for entry in "${!labels[@]}"; do
  collect "${labels[$entry]}" "${identities[$entry]}" || failed_all=1
done
exit "$failed_all"
