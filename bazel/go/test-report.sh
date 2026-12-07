#!/usr/bin/env bash
# The src of each go_test_report target (bazel/go/defs.bzl): a go_test's own binary run with the
# arguments of a part (its -test.run), as a go_test_part runs them, and then a report over the
# events of that run, which the target's verdict also rests on.
#
# The binary runs under rules_go's own wrapper with -test.v=test2json (GO_TEST_WRAP=1 and
# GO_TEST_WRAP_TESTV=1), as .bazelrc's ci configuration runs every Go test, so its output is this
# target's test.log and the wrapper writes this target's test.xml. That output is then made
# go test -json events (`go tool test2json -p <import path>`, the go of the target's tools), and the
# report runs over them: `<report> --report <events> [<report argument>...]`. The report runs
# whether the tests passed or not, so its reading is in the log either way, and the target fails
# where the binary failed or the report did.
#
# Usage (the target's args, from its runfiles root):
#   test-report.sh --binary <go test binary> --package <import path> [<test argument>...] -- <report> [<report argument>...]
set -euo pipefail

usage='usage: test-report.sh --binary <go test binary> --package <import path> [<test argument>...] -- <report> [<report argument>...]'
binary="" package=""
test_args=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  case $1 in
    --binary) binary=${2:?$usage}; shift 2 ;;
    --package) package=${2:?$usage}; shift 2 ;;
    *) test_args+=("$1"); shift ;;
  esac
done
[ -n "$binary" ] && [ -n "$package" ] && [ "$#" -ge 2 ] || { echo "test-report.sh: $usage" >&2; exit 2; }
shift
report=$1
shift

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/test-report.XXXXXX")
trap 'rm -rf "$work"' EXIT

tests=0
GO_TEST_WRAP=1 GO_TEST_WRAP_TESTV=1 "$binary" "${test_args[@]}" | tee "$work/output" || tests=${PIPESTATUS[0]}
events="$work/events.jsonl"
go tool test2json -p "$package" < "$work/output" > "$events"
echo "test-report.sh: $report over the events of $package's run"
verdict=0
"$report" --report "$events" "$@" || verdict=$?
if [ "$tests" -ne 0 ]; then
  echo "test-report.sh: the tests of $package exited $tests" >&2
fi
if [ "$verdict" -ne 0 ]; then
  echo "test-report.sh: $report refused the run of $package's tests (exit $verdict)" >&2
fi
[ "$tests" -eq 0 ] && [ "$verdict" -eq 0 ]
