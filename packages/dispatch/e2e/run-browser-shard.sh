#!/usr/bin/env bash
set -euo pipefail
unset GITHUB_WORKSPACE
scratch=${TMPDIR:?the Bun runner must supply a short private temporary directory}/browser
mkdir -p "${TEST_TMPDIR:?Bazel must supply a private test directory}/browser"
# Keep PostgreSQL's Unix socket paths short without putting the shard's files outside TEST_TMPDIR.
ln -s -- "$TEST_TMPDIR/browser" "$scratch"
export TMPDIR=$scratch
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=$scratch
fi
export GIO_USE_NETWORK_MONITOR=base
exec "$@"
