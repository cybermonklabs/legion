#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
binary=$root/${1:?expected tagged plan test runfile}
log=$(mktemp)
trap 'rm -f "$log"' EXIT

status=0
"$binary" -test.run '^TestAlignPlanStepsAgreesWithLean$' >"$log" || status=$?
summary=
while IFS= read -r line; do
  case $line in
    'leancompare: target=plan_align '*) summary=$line ;;
    *) printf '%s\n' "$line" ;;
  esac
done <"$log"
if [[ -z $summary ]]; then
  echo 'TestAlignPlanStepsAgreesWithLean emitted no comparison summary' >&2
  exit 1
fi
printf '%s\n' "$summary"
exit "$status"
