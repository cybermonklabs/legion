#!/usr/bin/env bash
# The test `<name>_run` that the service_test `<name>` of bazel/go/defs.bzl's go_test runs, once
# svcinit has started its services and their health checks have passed. It starts wrapper.sh
# with the test's arguments and environment, including each server's URL and the case caps.
set -euo pipefail

# rules_go gives a go_test that Bazel runs GO_TEST_RUN_FROM_BAZEL=1, which makes the binary change
# to its package's directory of the runfiles, where go test starts it; Bazel runs this script, not
# the binary, so the binary gets it here.
export GO_TEST_RUN_FROM_BAZEL=1
run=$SERVICE_TEST_INNER
if [ -n "${SERVICE_TEST_TOOLS:-}" ]; then
  export LEGION_WRAPPED_TEST=$run
  exec "$TEST_SRCDIR/$SERVICE_TEST_TOOLS" "$@"
fi
exec "$TEST_SRCDIR/$run" "$@"
