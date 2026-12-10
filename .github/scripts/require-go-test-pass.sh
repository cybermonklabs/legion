#!/usr/bin/env bash
# require-go-test-pass.sh: fails unless the Go test TEST passed, and only passed, in the results the
# leg LEG of .github/actions/bazel-test executed in this run. Bazel passes a go_test target whose
# test skipped or whose --test_filter matched no test, so a step that must show its one test ran
# runs this after the leg, with TEST and LEG in its env.
#
# LEG is the leg's directory under $RUNNER_TEMP/go-test-events/bazel, which bazel-test names
# <job>-<unit>-<leg>. Its executed.jsonl names, for each result the leg executed (not one Bazel
# reused), the file of that result's test2json events, relative to $RUNNER_TEMP/go-test-events,
# and only those files are read. It fails with an ::error:: when that index is missing or names no
# result, and when TEST's own terminal events (pass, skip, fail; a subtest's are the subtest's)
# across those files are anything but pass alone: a skip, a fail, a pass beside either, or none.
# A jq that fails on the index or on an events file fails it too. It runs under bash -e alone, the
# shell the steps' inline body ran under, so it holds no rule that body did not.
set -e

index="$RUNNER_TEMP/go-test-events/bazel/$LEG/executed.jsonl"
listed=
[ ! -f "$index" ] || listed=$(jq -r --arg dir "$RUNNER_TEMP/go-test-events" '"\($dir)/\(.events)"' "$index")
if [ -z "$listed" ]; then
  echo "::error::$index names no result this run executed, so nothing shows that $TEST ran"
  exit 1
fi
mapfile -t files <<<"$listed"
ends=$(jq -nr --arg test "$TEST" '[inputs | select(.Test == $test) | .Action | select(. == "pass" or . == "skip" or . == "fail")] | unique | join(" ")' "${files[@]}")
if [ "$ends" != pass ]; then
  echo "::error::$TEST ended in '${ends:-no event of its own}' in this run's events, not in a pass alone: ${files[*]}"
  exit 1
fi
echo "$TEST passed in this run: ${files[*]}"
