#!/bin/sh
# Runs every codegraph-base test file (test/*.test.mjs) with Node's test runner: the Bazel target
# //packages/daemon:codegraph_base_test, and by hand from any directory.
set -eu
cd -- "$(dirname -- "$0")"
exec node --test --test-concurrency=4 ./*.test.mjs
