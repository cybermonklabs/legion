#!/usr/bin/env bash
# Runs TestAcquireAgreesWithLean in the workflow test binary that links the take-in rule's Lean copy,
# and ends with its leancompare line, which the counted runner reads last.
set -euo pipefail

root=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
binary=$root/${1:?expected the tagged workflow test runfile}
log=$(mktemp)
trap 'rm -f "$log"' EXIT

status=0
# GO_TEST_WRAP=0: under bazel test, rules_go's wrapper would write the Go test's report over this
# harness's own.
GO_TEST_WRAP=0 "$binary" -test.run '^TestAcquireAgreesWithLean$' >"$log" || status=$?
summary=
while IFS= read -r line; do
  case $line in
    'leancompare: target=acquire_compare '*) summary=$line ;;
    *) printf '%s\n' "$line" ;;
  esac
done <"$log"
if [[ -z $summary ]]; then
  echo 'TestAcquireAgreesWithLean emitted no comparison summary' >&2
  exit 1
fi
printf '%s\n' "$summary"
exit "$status"
