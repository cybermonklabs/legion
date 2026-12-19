#!/usr/bin/env bash
# gazelle-diff.sh <runner>: the Gazelle diff of the tree a test declares, the program of
# //:gazelle_test. It runs <runner>, the runfiles path of the runner the gazelle rule writes with
# mode diff (`gazelle update -mode diff`, //:gazelle_diff), in the copy of the test's declared files
# that the source_tree tool made (LEGION_TEST_CHECKOUT), which it names as the workspace Gazelle
# reads (BUILD_WORKSPACE_DIRECTORY). So Gazelle reads no checkout and writes into none, and Bazel
# reuses the result until a declared file changes. Gazelle prints each difference and fails where
# a BUILD.bazel is not the one it writes; this script then names the command that writes them.
set -euo pipefail

runner=${1:?usage: gazelle-diff.sh <runfiles path of the gazelle runner>}
export BUILD_WORKSPACE_DIRECTORY=${LEGION_TEST_CHECKOUT:?the target names the source_tree tool, whose copy Gazelle reads}
cd "$BUILD_WORKSPACE_DIRECTORY"
status=0
"$TEST_SRCDIR/$runner" || status=$?
if [ "$status" -ne 0 ]; then
  echo "gazelle-diff: Gazelle exited $status: run \`bazel run //:gazelle\` from the repository root and commit the BUILD.bazel files it writes" >&2
fi
exit "$status"
