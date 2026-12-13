#!/usr/bin/env bash
# The test `<name>_run` that the service_test `<name>` of bazel/go/defs.bzl's go_test runs, once
# svcinit has started its services and their health checks have passed: it runs the rules_go test
# binary `<name>_inner` with the arguments and the environment svcinit hands it, which are the
# service_test's, each server's URL among them.
#
# Where GO_CPU_DIR is set (.github/actions/bazel-test's go-cpu-exec input) it runs the binary
# through .github/scripts/go-cpu-exec.py --bazel, so the CPU record holds a row of the Go binary
# alone: the job's --run_under wraps svcinit, which the wrapper runs with no row, since it is no
# rules_go test, and the servers are svcinit's children, not the binary's. Otherwise it execs the
# binary. Both paths are runfiles of the target (SERVICE_TEST_INNER, SERVICE_TEST_GO_CPU_EXEC).
#
# Where the go_test also names tools, SERVICE_TEST_TOOLS is bazel/tools/with-tools.sh, which
# resolves the tools this target's env declares and then execs what LEGION_WRAPPED_TEST names.
set -euo pipefail

inner=$TEST_SRCDIR/$SERVICE_TEST_INNER
# rules_go gives a go_test that Bazel runs GO_TEST_RUN_FROM_BAZEL=1, which makes the binary change
# to its package's directory of the runfiles, where go test starts it; Bazel runs this script, not
# the binary, so the binary gets it here.
export GO_TEST_RUN_FROM_BAZEL=1
run=$SERVICE_TEST_INNER
if [ -n "${GO_CPU_DIR:-}" ]; then
  run=$SERVICE_TEST_GO_CPU_EXEC
  set -- --bazel "$inner" "$@"
fi
if [ -n "${SERVICE_TEST_TOOLS:-}" ]; then
  export LEGION_WRAPPED_TEST=$run
  exec "$TEST_SRCDIR/$SERVICE_TEST_TOOLS" "$@"
fi
exec "$TEST_SRCDIR/$run" "$@"
