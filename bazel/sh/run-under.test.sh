#!/usr/bin/env bash
# The check that `bazel test` runs this test under bazel/sh/test-path.sh, .bazelrc's --run_under: the
# target declares no data, and only that option puts the program into a test's runfiles. A .bazelrc
# without the option line fails it.
#
# Run it with Bazel: bazel test //bazel/sh:run_under_test
set -euo pipefail

program=${TEST_SRCDIR:?run it with bazel test}/_main/bazel/sh/test-path.sh
if [ -x "$program" ]; then
  echo "PASS: the test runs under $program"
else
  echo "FAIL: $program is not in this test's runfiles, so .bazelrc runs no test under it (--run_under)" >&2
  exit 1
fi
