#!/usr/bin/env bash
# Runs a test binary of go_test_by_hand (by_hand.bzl) from its package's directory, as bazel test
# does: rules_go's test main changes into that directory only where TEST_SRCDIR and TEST_WORKSPACE
# name the runfiles (go/tools/bzltestutil/chdir), and bazel run sets neither.
set -euo pipefail

binary=${1:?usage: by-hand.sh <test binary, as a path under the main repository> <argument>...}
shift
if [[ -n ${RUNFILES_DIR:-} ]]; then
  runfiles=$RUNFILES_DIR
elif [[ -d $0.runfiles ]]; then
  runfiles=$(cd "$0.runfiles" && pwd)
else
  echo "by-hand.sh: $0 has no runfiles directory: start it with bazel run" >&2
  exit 2
fi
export TEST_SRCDIR=$runfiles TEST_WORKSPACE=_main GO_TEST_RUN_FROM_BAZEL=1
exec "$runfiles/_main/$binary" "$@"
