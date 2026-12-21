#!/usr/bin/env bash
# The Gazelle diff of //:gazelle_test: the repository's Gazelle (//:gazelle, with the
# configuration of the root BUILD.bazel) in diff mode over the tree it runs from, which
# bazel/sh/checkout.sh gives it: the target's declared files, every file of the tree, made a git
# repository of the paths the checkout tracks (the source_tree_tracked tool). It prints the diff and
# fails when Gazelle would change a BUILD file, or when Gazelle fails, as
# `bazel run //:gazelle -- -mode=diff` does in the checkout, and then names the command that writes
# the BUILD files.
#
# Usage (the target's run): GAZELLE=<rlocation path of //:gazelle> bazel/gazelle-diff.sh
set -euo pipefail

runfiles=${TEST_SRCDIR:?gazelle-diff.sh runs under bazel test, which sets TEST_SRCDIR}
gazelle=$runfiles/${GAZELLE:?the target names //:gazelle in GAZELLE}
# Gazelle's runner finds its binary, the Go SDK and the repository configuration through the
# runfiles library, and takes the workspace to update from BUILD_WORKSPACE_DIRECTORY.
export RUNFILES_DIR=${RUNFILES_DIR:-$runfiles}
export BUILD_WORKSPACE_DIRECTORY=$PWD
status=0
"$gazelle" -mode=diff || status=$?
if [ "$status" -ne 0 ]; then
  echo "gazelle-diff.sh: Gazelle exited $status: run \`bazel run //:gazelle\` from the repository root and commit the BUILD.bazel files it writes" >&2
fi
exit "$status"
