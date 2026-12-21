#!/usr/bin/env bash
# Run just the child first-start comparison in the workflow entry's linked test binary.
set -euo pipefail

binary=${RUNFILES_DIR:-$0.runfiles}/${1:?expected the linked workflow test binary}
status=0
output=$(GO_TEST_RUN_FROM_BAZEL=1 GO_TEST_WRAP=0 LEGION_LEAN_EXPECTED=1 \
  "$binary" -test.v -test.run '^TestChildFirstStartAgreesWithLean$') || status=$?

# The Go harness writes PASS or FAIL after the test. Keep those diagnostics, but put the
# test's actual count last for the counted runner, and refuse a missing comparison.
summary=
while IFS= read -r line; do
  case "$line" in
    'leancompare: target=child_first_start_compare '*) summary=$line ;;
    *) printf '%s\n' "$line" ;;
  esac
done <<< "$output"
if [[ -z $summary ]]; then
  echo 'child first-start comparison did not report a result' >&2
  exit 1
fi
printf '%s\n' "$summary"
exit "$status"
