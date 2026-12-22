#!/usr/bin/env bash
# bazel run does not supply the test sandbox's runfiles or scratch variables.
set -euo pipefail
runfiles=${RUNFILES_DIR:-$0.runfiles}
if [ ! -d "$runfiles/_main" ]; then runfiles=$PWD/..; fi
runfiles=$(realpath "$runfiles")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
status=0
TEST_SRCDIR=$runfiles TEST_TMPDIR=$work TEST_UNDECLARED_OUTPUTS_DIR=$work/outputs \
  "$runfiles/${LEAN_RUN_DEADLINE:?cores.bzl names deadline.sh}" "${TEST_TIMEOUT:?cores.bzl sets the deadline}" \
  "$runfiles/${LEAN_TOOLS_WRAPPER:?cores.bzl names with-tools.sh}" "$@" || status=$?
if ((status != 0)) && [ -d "$work/outputs" ]; then
  shopt -s nullglob
  outputs=("$work/outputs/"*)
  if ((${#outputs[@]})); then
    if [ -n "${BUILD_WORKING_DIRECTORY:-}" ] &&
      failures=$(mktemp -d "$BUILD_WORKING_DIRECTORY/lean-failures.XXXXXX") &&
      cp -R "${outputs[@]}" "$failures/"; then
      printf 'Saved failing inputs to %s\n' "$failures" >&2
    else
      trap - EXIT
      printf 'Could not export failing inputs; originals remain in %s\n' "$work/outputs" >&2
    fi
  fi
fi
exit "$status"
