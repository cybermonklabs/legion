#!/usr/bin/env bash
set -euo pipefail

# by-hand.sh <test binary, as a path under the main repository> <argument>..., or, where the
# go_test_by_hand target names tools, by-hand.sh <argument>... with the binary's runfile in
# LEGION_WRAPPED_TEST: with-tools.sh then puts each tool in its environment and runs it.
if [[ -n ${RUNFILES_DIR:-} ]]; then
  runfiles=$RUNFILES_DIR
elif [[ -d $0.runfiles ]]; then
  runfiles=$(cd "$0.runfiles" && pwd)
else
  echo "by-hand.sh: $0 has no runfiles directory: start it with bazel run" >&2
  exit 2
fi
export TEST_SRCDIR=$runfiles TEST_WORKSPACE=_main GO_TEST_RUN_FROM_BAZEL=1
if [[ -n ${LEGION_WRAPPED_TEST:-} ]]; then
  exec "$runfiles/_main/bazel/tools/with-tools.sh" "$@"
fi
binary=${1:?usage: by-hand.sh <test binary, as a path under the main repository> <argument>...}
shift
exec "$runfiles/_main/$binary" "$@"
