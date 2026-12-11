#!/usr/bin/env bash
# Run a direct test invocation with unzipped test outputs and capture its target evidence.
# The following dispatch-results action reports it. Test failure wins over capture failure;
# capture failure fails an otherwise passing invocation.
set -euo pipefail
[ "$#" -ge 3 ] || { echo 'usage: bazel-test-direct.sh <job> <unit> <invocation> [bazel test arguments...]' >&2; exit 2; }
job=$1 unit=$2 invocation=$3
shift 3
out=${RUNNER_TEMP:?}/bazel-test/$job-$unit-$invocation
mkdir -p "$out"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  printf 'invoked=true\nresults=%s\n' "$out" >> "$GITHUB_OUTPUT"
fi
status=0
bazel test "$@" --nozip_undeclared_test_outputs --build_event_json_file="$out/bep.json" || status=$?
capture=0
COMMAND=test "$(dirname -- "${BASH_SOURCE[0]}")/bazel-target-capture.sh" "$out" "$@" || capture=$?
[ "$status" -eq 0 ] || exit "$status"
exit "$capture"
