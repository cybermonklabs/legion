#!/usr/bin/env bash
# The src of a harness_test that runs Node test files (bazel/sh/defs.bzl): the node first on PATH,
# the pinned Node the target's tools = ["node"] puts there (bazel/tools/defs.bzl), runs
# `node --test <file>...` in <directory> of the runfiles tree.
#
# Usage (the target's args): node-test.sh <directory from the root> <file>...
set -euo pipefail

directory=${1:?usage: node-test.sh <directory> <file>...}
shift
[ "$#" -gt 0 ] || { echo "node-test.sh: no test file to run" >&2; exit 2; }
cd "$TEST_SRCDIR/_main/$directory"
exec node --test "$@"
