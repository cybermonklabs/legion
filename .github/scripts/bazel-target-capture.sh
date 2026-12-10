#!/usr/bin/env bash
# Keep Bazel's existing per-TestResult record and its own referenced testlogs.
# This adapter selects no target and changes no execution/cache decision.
set -euo pipefail
out=${1:?usage: bazel-target-capture.sh <invocation-directory> [declared Bazel flags...]}
shift
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# Capture only configuration names, never test-environment values from the flags.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir/../../bazel" python3 -c \
  'import json,sys; from bazel_patterns import configurations; print(json.dumps(configurations(sys.argv[1:])))' \
  "$@" > "$out/configs.json"
[ -f "$out/bep.json" ] || { echo 'bazel-target-capture: the invocation left no build-event file' >&2; exit 1; }
jq -c 'select(.id.testResult) |
  {id: .id.testResult, status: .testResult.status,
   execution: (if .testResult.cachedLocally then "reused-local"
               elif .testResult.executionInfo.cachedRemotely then "reused-remote"
               else "executed" end)}' "$out/bep.json" > "$out/test-results.jsonl"
while IFS= read -r uri; do
  case "$uri" in file://*) log=${uri#file://} ;; *) echo '::warning::bazel-target-capture: a test log has no local copy; target reporting will refuse the unreadable source' >&2; continue ;; esac
  dir=$(dirname -- "$log")
  [ -d "$dir" ] || { echo '::warning::bazel-target-capture: a referenced testlogs directory is unavailable; target reporting will refuse the unreadable source' >&2; continue; }
  relative=${dir#*/testlogs/}
  [ "$relative" != "$dir" ] || { echo 'bazel-target-capture: the log names no testlogs directory' >&2; exit 1; }
  mkdir -p "$out/testlogs/$relative"
  cp -RL -- "$dir/." "$out/testlogs/$relative/"
done < <(jq -r 'select(.id.testResult) | .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$out/bep.json")
