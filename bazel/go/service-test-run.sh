#!/bin/sh
# shellcheck shell=bash
legion_runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
if [ -n "${TEST_SRCDIR:-}${RUNFILES_DIR:-}${TEST_TARGET:-}${RUNFILES_MANIFEST_FILE:-}" ] || [ -d "$legion_runfiles" ]; then
  # shellcheck source=/dev/null
  . "$legion_runfiles/_main/bazel/sh/runtime.sh" || exit
  legion_bash_bootstrap "$@"
elif [ -z "${BASH_VERSION:-}" ] || [ "${BASH##*/}" = sh ]; then
  exec bash "$0" "$@"
fi
set -euo pipefail

export GO_TEST_RUN_FROM_BAZEL=1
run=$SERVICE_TEST_INNER
if [ -n "${SERVICE_TEST_TOOLS:-}" ]; then
  export LEGION_WRAPPED_TEST=$run
  exec "$TEST_SRCDIR/$SERVICE_TEST_TOOLS" "$@"
fi
exec "$TEST_SRCDIR/$run" "$@"
