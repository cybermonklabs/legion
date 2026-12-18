#!/usr/bin/env bash
# check-test-sleeps.sh: testsleep's rule over the tests of the four Go modules (packages/daemon,
# packages/envoy, packages/envoy/infra, tools): no real-clock sleep past the list
# packages/envoy/internal/lint/testsleep/sleeps.txt, and a list that only gets shorter. The command
# sleeplist (packages/envoy/internal/lint/testsleep/sleeplist) reads each test file by its syntax,
# judges the tree against the list and the list against the list and the seed at the change's
# base, TEST_SLEEPS_BASE, which this script reads out of git and hands it as files. Each finding is
# a line "<file>:<line>[:<column>]: testsleep: <detail>".
#
# The Bazel test //.github/scripts:check_test_sleeps runs it through with-legion-base.sh, which sets
# TEST_SLEEPS_BASE from LEGION_BASE_SHA, or sets nothing where the run carries the no-base fact
# CI_COMPARISON_KIND=none; then the list is judged against the seed alone, which proves no
# shrink-only result. The target gives the sleeplist that Bazel built in TEST_SLEEPS_CHECK, a path
# of its runfiles; without it, as in a run by hand, this script builds sleeplist with the host go.
# git fetches a file of the base that the blobless checkout lacks as it reads it.
#
# Exits 0 with no finding, 1 with one, and 2 when it has neither a base nor the no-base fact, or
# cannot read the base's list or seed.
#
# Run in the checkout: TEST_SLEEPS_BASE=<commit> .github/scripts/check-test-sleeps.sh, or
# CI_COMPARISON_KIND=none .github/scripts/check-test-sleeps.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
cd "$root"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

if [ -n "${TEST_SLEEPS_CHECK:-}" ]; then
  sleeplist=${TEST_SRCDIR:?check-test-sleeps.sh: TEST_SLEEPS_CHECK names a runfile, and TEST_SRCDIR is unset}/_main/$TEST_SLEEPS_CHECK
else
  sleeplist=$work/sleeplist
  (cd packages/envoy && go build -o "$sleeplist" ./internal/lint/testsleep/sleeplist)
fi

args=(check -root "$root")
if [ -n "${TEST_SLEEPS_BASE:-}" ]; then
  args+=(-base "$TEST_SLEEPS_BASE")
  for file in list seed; do
    case $file in
      list) path=packages/envoy/internal/lint/testsleep/sleeps.txt ;;
      seed) path=packages/envoy/internal/lint/testsleep/seed.txt ;;
    esac
    if ! entry=$(git ls-tree "$TEST_SLEEPS_BASE" -- "$path"); then
      echo "::error::check-test-sleeps.sh: git cannot read the tree of the base $TEST_SLEEPS_BASE" >&2
      exit 2
    fi
    [ -n "$entry" ] || continue
    if ! git show "$TEST_SLEEPS_BASE:$path" >"$work/$file"; then
      echo "::error::check-test-sleeps.sh: git cannot read $path at the base $TEST_SLEEPS_BASE" >&2
      exit 2
    fi
    args+=("-base-$file" "$work/$file")
  done
elif [ "${CI_COMPARISON_KIND:-}" = none ]; then
  args+=(-no-base)
else
  echo "::error::check-test-sleeps.sh: TEST_SLEEPS_BASE is not set and the run carries no CI_COMPARISON_KIND=none: with-legion-base.sh sets one of them" >&2
  exit 2
fi
"$sleeplist" "${args[@]}"
