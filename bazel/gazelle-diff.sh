#!/usr/bin/env bash
# gazelle-diff.sh <runfiles path of //:gazelle_diff>: the src of //:gazelle_test. It copies the
# repository's files the test holds (//:tree, under _main of its runfiles) into a tree of real files
# under $TEST_TMPDIR, and runs Gazelle's update in diff mode over that copy, through the runner
# //:gazelle_diff, which runs the same Gazelle with the same configuration as `bazel run //:gazelle`.
# It fails when Gazelle fails or would change a BUILD.bazel file, after Gazelle prints the
# difference. Gazelle reads only the copy, so the test reads no file Bazel does not give it, and an
# identical tree reuses its result.
set -euo pipefail

runner=${1:?usage: gazelle-diff.sh <runfiles path of //:gazelle_diff>}
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}}
copy=$TEST_TMPDIR/tree
mkdir -p "$copy"
cp -RL "$runfiles/_main/." "$copy/"

# The runner finds Gazelle, the Go SDK and the go_deps repository configuration in this test's
# runfiles, and takes the repository's root from BUILD_WORKSPACE_DIRECTORY.
export RUNFILES_DIR=$runfiles
cd "$copy"
status=0
BUILD_WORKSPACE_DIRECTORY=$copy "$runfiles/$runner" || status=$?
if [ "$status" -ne 0 ]; then
  echo "gazelle-diff.sh: Gazelle exited $status: it failed, or the BUILD.bazel files above differ from what it writes. Run \`bazel run //:gazelle\` from the repository's root and commit what it writes." >&2
fi
exit "$status"
