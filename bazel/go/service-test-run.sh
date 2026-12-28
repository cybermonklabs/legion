#!/usr/bin/env bash
set -euo pipefail

export GO_TEST_RUN_FROM_BAZEL=1
run=$SERVICE_TEST_INNER
if [ -n "${SERVICE_TEST_TOOLS:-}" ]; then
  export LEGION_WRAPPED_TEST=$run
  exec "$TEST_SRCDIR/$SERVICE_TEST_TOOLS" "$@"
fi
exec "$TEST_SRCDIR/$run" "$@"
