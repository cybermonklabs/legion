#!/bin/sh
# Runs codegraph-base test files with Node's test runner: the files named as arguments (each Bazel target
# //packages/daemon:codegraph_base_<file>_test names one), else every test/*.test.mjs. Runs from any directory.
set -eu
cd -- "$(dirname -- "$0")"
[ "$#" -gt 0 ] || set -- ./*.test.mjs
exec node --test --test-concurrency=4 "$@"
