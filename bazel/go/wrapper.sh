#!/usr/bin/env bash
# The src of the public test of a tagged or checked Go wrapper (bazel/go/defs.bzl: go_test with
# `tagged` or `check`, go_test_part with `check`, go_tagged_test), which runs the wrapper's inner
# go_test. With a deadline, bazel/sh/deadline.sh runs this script, so the deadline bounds the
# naming of the tests, the inner and the check together.
#
#   --tagged <tagged-tests> <tag> <package directory>
#       runs tagged-tests over the package's test files first, and gives the inner
#       -test.run <the tag's tests> before its other arguments; a refusal fails the test, and no
#       test runs.
#   --check <check>
#       saves the inner's output, its stdout and stderr together, to
#       $TEST_UNDECLARED_OUTPUTS_DIR/inner.log as well, and once the inner has passed runs
#       <check> <that log> <the inner's arguments>; the test fails when the check fails.
# The inner and the check run with the test's own environment (XML_OUTPUT_FILE as Bazel set it)
# and its working directory, the runfiles root of the main repository, from which the target's
# $(rootpath) arguments are found.
#
# Usage (the target's args):
#   wrapper.sh [--tagged <tagged-tests> <tag> <package directory>] [--check <check>] <inner> [<argument>...]
set -euo pipefail

usage='usage: wrapper.sh [--tagged <tagged-tests> <tag> <package directory>] [--check <check>] <inner> [<argument>...]'
tagged_tests= tag= package= check=
while [ "$#" -gt 0 ]; do
  case $1 in
    --tagged)
      [ "$#" -ge 4 ] || { echo "$usage" >&2; exit 2; }
      tagged_tests=$2 tag=$3 package=$4
      shift 4 ;;
    --check)
      [ "$#" -ge 2 ] || { echo "$usage" >&2; exit 2; }
      check=$2
      shift 2 ;;
    *) break ;;
  esac
done
if [ "$#" -eq 0 ]; then
  echo "$usage" >&2
  exit 2
fi
inner=$1
shift

arguments=("$@")
if [ -n "$tag" ]; then
  if ! pattern=$("$tagged_tests" --tag "$tag" "$package"); then
    echo "wrapper.sh: tagged-tests refused the tests of $package tagged $tag, so no test ran" >&2
    exit 1
  fi
  arguments=(-test.run "$pattern" "${arguments[@]}")
fi

if [ -z "$check" ]; then
  exec "$inner" "${arguments[@]}"
fi

outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR for a test}
mkdir -p "$outputs"
log=$outputs/inner.log
set +e
"$inner" "${arguments[@]}" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
set -e
if [ "$status" -ne 0 ]; then
  exit "$status"
fi
check_status=0
"$check" "$log" "${arguments[@]}" || check_status=$?
if [ "$check_status" -ne 0 ]; then
  echo "wrapper.sh: the inner passed, and its check $check failed (status $check_status) over $log" >&2
  exit "$check_status"
fi
