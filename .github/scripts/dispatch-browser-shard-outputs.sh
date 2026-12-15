#!/usr/bin/env bash
# Restore one browser shard target's cached test outputs for the existing artifact uploads.
# The BEP names every file Bazel materialized, after execution or test-result reuse alike.
# Prefer the shared action's retained first invocation when a daily run overwrites live testlogs.
# Never borrow a previous lane's RUNNER_TEMP files or a fresh comparison's live output.
#
#   dispatch-browser-shard-outputs.sh <shard> <full|pull-request|references> <bep.json>
#
# The workflow passes --nozip_undeclared_test_outputs. Every shard target is external, so Bazel
# runs it on the runner and its outputs are local; a result served from the cache would bring its
# outputs through setup-bazel's --remote_download_regex=.*testlogs/.* (remote-cache.sh).
# This consumer copies only this target's reports, record and traces. Missing required output
# fails by target and leg, while any available diagnostics remain available for upload.
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "::error::dispatch-browser-shard-outputs.sh takes <shard> <full|pull-request|references> <bep.json>" >&2
  exit 1
fi
shard=$1
lane=$2
bep=$3
case "$shard" in [1-6]) ;; *) echo "::error::invalid browser shard: $shard" >&2; exit 1 ;; esac
case "$lane" in full | pull-request | references) ;; *) echo "::error::invalid browser lane: $lane" >&2; exit 1 ;; esac
label="//packages/dispatch:e2e_${lane//-/_}_shard_$shard"

# The references step can follow a pull-request step in the same job. Clear only these
# restored artifact directories, even if this invocation failed before producing a BEP.
rm -rf "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP/test-results"
if [ ! -s "$bep" ]; then
  echo "::error::$label (shard-$shard): no Bazel result file at $bep" >&2
  exit 1
fi
retained="$(dirname "$bep")/testlogs"
if [ -d "$(dirname "$bep")/daily" ] && [ ! -d "$retained" ]; then
  echo "::error::$label (shard-$shard): daily comparison has no retained first-invocation test outputs" >&2
  exit 1
fi
if ! files=$(jq -ers --arg label "$label" '
  [.[] | select(.id.testResult.label == $label)] |
  if length != 1 then error("expected one test result for " + $label)
  else .[0].testResult.testActionOutput as $outputs |
    ([$outputs[]? | select(.name == "test.log")] |
      if length > 1 then error("ambiguous test.log for " + $label) else .[0].uri // "" end) as $log |
    $outputs[]? | select(.name | startswith("test.outputs/")) |
    [.name, .uri, $log] | @tsv
  end' "$bep"); then
  echo "::error::$label (shard-$shard): could not read its cached test outputs from $bep" >&2
  exit 1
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
  source=${uri#file://}
  # Bazel percent-encodes a file URI's path, such as a space in an attachment name.
  if [[ $source == *%* ]]; then
    source=$(python3 -c 'import sys, urllib.parse; sys.stdout.buffer.write(urllib.parse.unquote_to_bytes(sys.argv[1]))' "$source")
  fi
  if [ -d "$retained" ]; then
    # The shared action snapshots this invocation before its daily fresh run can overwrite
    # Bazel's live testlogs. Every output is relative to this result's own test.log directory.
    if [[ $log != file://*/testlogs/*/test.log ]]; then
      echo "::error::$label (shard-$shard): no retained testlogs mapping for $log" >&2
      failed=1
      continue
    fi
    testdir=${log#*/testlogs/}
    testdir=${testdir%/test.log}
    source="$retained/$testdir/$name"
  fi
  if [[ $uri != file:///* ]] || [ ! -f "$source" ]; then
    echo "::error::$label (shard-$shard): Bazel did not materialize $name at $source" >&2
    failed=1
    continue
  fi
  destination="$RUNNER_TEMP/$relative"
  mkdir -p "$(dirname "$destination")"
  cp -L -- "$source" "$destination" || failed=1
done <<< "$files"

for required in \
  "leg-report/blob-report/report-shard-$shard.zip" \
  "leg-report/rows/shard-$shard.txt" \
  dispatch-e2e-record/weed.log dispatch-e2e-record/file-store-prepared.txt \
  dispatch-e2e-record/file-store-check.txt \
  "leg-report/rows/shard-$shard.selection.jsonl" \
  "leg-report/rows/shard-$shard.ran.jsonl"; do
  if [ ! -s "$RUNNER_TEMP/$required" ]; then
    echo "::error::$label (shard-$shard): missing required cached output $required" >&2
    failed=1
  fi
done
exit "$failed"
