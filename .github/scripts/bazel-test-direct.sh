#!/usr/bin/env bash
# Run an inventoried direct test invocation unchanged, adding only result capture.
# The caller follows this step with the existing dispatch-results action.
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
"$(dirname -- "${BASH_SOURCE[0]}")/bazel-target-capture.sh" "$out" "$@" || capture=$?
[ "$status" -eq 0 ] || exit "$status"
exit "$capture"
