#!/usr/bin/env bash
# Runs dispatch-readme-guard as //packages/envoy/cmd/dispatch-readme-guard:readme_guard does: with
# the working tree's envoy-dispatch and the steps file of @dispatch_readme_revisions
# (revisions.bzl), beside which lie the declared builds the steps name. Bazel hands each as a
# runfiles path, which this script resolves under TEST_SRCDIR: the steps file is in another
# repository's runfiles, which the copy harness.sh runs this script in does not hold.
#
# Usage: readme-guard.sh <guard> <working tree's envoy-dispatch> <steps file>, each a runfiles path.
# Exits with the guard's status: 0 passed, 1 refused, 2 could not judge.
set -euo pipefail

usage='usage: readme-guard.sh <guard> <envoy-dispatch> <steps file>, each a runfiles path'
[ "$#" -eq 3 ] || { echo "$usage" >&2; exit 2; }
[ -n "${TEST_SRCDIR:-}" ] || { echo "readme-guard.sh: TEST_SRCDIR is unset: the script runs as the readme_guard target" >&2; exit 2; }
exec "$TEST_SRCDIR/$1" --head "$TEST_SRCDIR/$2" --builds "$TEST_SRCDIR/$3"
