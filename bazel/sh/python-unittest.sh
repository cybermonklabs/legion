#!/usr/bin/env bash
# The src of a harness_test that runs a Python unittest step (bazel/sh/defs.bzl): the host's
# python3 (on PATH) runs `python3 -m unittest -v <module>...` in <directory> of the runfiles tree,
# as the step runs it in the checkout. No bytecode is written: a test that imports from its
# resolved path would write __pycache__ into the source tree.
#
# Usage (the target's args): python-unittest.sh <directory from the root> <module>...
set -euo pipefail

directory=${1:?usage: python-unittest.sh <directory> <module>...}
shift
[ "$#" -gt 0 ] || { echo "python-unittest.sh: no test module to run" >&2; exit 2; }
cd "$TEST_SRCDIR/_main/$directory"
exec python3 -B -m unittest -v "$@"
