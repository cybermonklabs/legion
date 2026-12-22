#!/usr/bin/env bash
# The src of a harness_test that runs Python unittest modules (bazel/sh/defs.bzl): the host's
# python3 (on PATH) runs `python3 -m unittest -v <module>...` in <directory> of a copy of the
# runfiles tree, links dereferenced, as harness.sh makes one. In the runfiles tree itself each file
# links into the checkout, so a module that resolves its own path would read the checkout, which
# holds every file whether or not the target's data names it.
#
# Usage (the target's args): python-unittest.sh <directory from the root> <module>...
set -euo pipefail

directory=${1:?usage: python-unittest.sh <directory> <module>...}
shift
[ "$#" -gt 0 ] || { echo "python-unittest.sh: no test module to run" >&2; exit 2; }
root=$TEST_TMPDIR/root
mkdir -p "$root"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
cd "$root/$directory"
exec python3 -B -m unittest -v "$@"
