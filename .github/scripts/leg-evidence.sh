#!/usr/bin/env bash
# leg-evidence.sh <job> <leg> <ordinary|fresh>: keeps one Bazel run of a test leg's evidence beside
# that run's build event file, before a later run of the leg can overwrite bazel-testlogs. The legs
# of ci.yaml's test jobs (.github/scripts/ci-leg.sh) write a run's BEP to
# $RUNNER_TEMP/leg/<run>/bep.json with --nobuild_event_json_file_path_conversion, so each file the
# BEP names is a file:// path even when the remote cache served the result, and with
# --nozip_undeclared_test_outputs, so each target's test.outputs is a directory. The evidence step
# after the ordinary run calls this with `ordinary`; on a scheduled main run the daily step calls it
# with `fresh` for its own run. Into $RUNNER_TEMP/leg/<run>/ it writes:
#   test-results.jsonl  one line per testResult event: its BEP id, its native status and where the
#                       result came from (`executed`, `reused-local` for cachedLocally,
#                       `reused-remote` for executionInfo.cachedRemotely);
#   testlogs/<package>/<target>/
#                       the directory of each test.log the BEP names, copied whole with links
#                       dereferenced: test.log, test.xml, test.outputs/ and, for a retried test,
#                       test_attempts/. The directory is found from the test.log URI, so the path
#                       holds whatever configuration the run chose. A path with no testlogs
#                       directory in it, or one that is gone (a remote hit Bazel did not download),
#                       is named on stderr and not copied.
# This is the evidence copy the bazel-test action made beside its BEP, for one BEP and one
# directory. A BEP line that is not JSON (a run cut off while writing its last event) is skipped,
# so the events before it are still kept; the leg's verdict reads the BEP itself and calls such a
# file incomplete. A run that left no BEP has nothing to keep: the script exits 0 and the leg's
# verdict names the missing file. A usage it does not know exits 2.
set -euo pipefail

usage='usage: leg-evidence.sh <job> <leg> <ordinary|fresh>'
if [ "$#" -ne 3 ]; then
  echo "::error::$usage" >&2
  exit 2
fi
job=$1 leg=$2 run=$3
case "$run" in
  ordinary | fresh) ;;
  *)
    echo "::error::$usage" >&2
    exit 2
    ;;
esac
out="${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}/leg/$run"
bep="$out/bep.json"
if [ ! -f "$bep" ]; then
  echo "leg-evidence.sh: $job leg $leg: the $run run left no $bep, so there is no evidence to keep"
  exit 0
fi

jq -R -c 'fromjson? | select(.id.testResult) |
  {id: .id.testResult, status: .testResult.status,
   execution: (if .testResult.cachedLocally then "reused-local"
               elif .testResult.executionInfo.cachedRemotely then "reused-remote"
               else "executed" end)}' "$bep" > "$out/test-results.jsonl"

logs=$(jq -R -r 'fromjson? | select(.id.testResult) | .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$bep")
copied=0
while IFS= read -r uri; do
  [ -n "$uri" ] || continue
  log=${uri#file://}
  dir=$(dirname -- "$log")
  if [ "$log" = "$uri" ]; then
    echo "leg-evidence.sh: $job leg $leg: $run test.log $uri is no file:// path; not copied" >&2
    continue
  fi
  case "$dir" in
    */testlogs/*) ;;
    *)
      echo "leg-evidence.sh: $job leg $leg: $run test.log $uri is under no testlogs directory; not copied" >&2
      continue
      ;;
  esac
  if [ ! -d "$dir" ]; then
    echo "leg-evidence.sh: $job leg $leg: $run test.log directory $dir is not on this runner; not copied" >&2
    continue
  fi
  relative=${dir#*/testlogs/}
  mkdir -p "$out/testlogs/$relative"
  cp -RL -- "$dir/." "$out/testlogs/$relative/"
  copied=$((copied + 1))
done <<< "$logs"

echo "leg-evidence.sh: $job leg $leg: kept $(wc -l < "$out/test-results.jsonl") $run test result(s) and $copied test.log director(ies) in $out"
