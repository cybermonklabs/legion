#!/usr/bin/env bash
# The run-under command of every test (.bazelrc's `test --run_under`): it makes the runfiles paths
# a target's env holds for its tools (bazel/tools/defs.bzl) absolute, and then runs the test in its
# own process (exec), so the test's pid, its process group and its signals are Bazel's own.
#   LEGION_TOOL_PATH   runfiles paths of executables: each one's directory goes first on PATH, the
#                      first listed first
#   LEGION_TOOL_FILES  names of variables that each hold a runfiles path: each becomes that file's
#                      absolute path
#   LEGION_TOOL_DIRS   names of variables that each hold a runfiles path: each becomes the absolute
#                      path of the directory that holds that file
# A test whose env names none of them runs with its environment as Bazel made it. A second
# run-under command a CI step names follows this one (`--run_under='//bazel/tools:with_tools
# <command>'`), and runs with the tools in place.
set -euo pipefail

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
resolve() {
  if [ -z "$runfiles" ]; then
    echo "with-tools.sh: neither TEST_SRCDIR nor RUNFILES_DIR names the runfiles $1 is in" >&2
    exit 2
  fi
  if [ ! -e "$runfiles/$1" ]; then
    echo "with-tools.sh: the target's runfiles hold no $1" >&2
    exit 2
  fi
  printf '%s/%s' "$runfiles" "$1"
}

if [ -n "${LEGION_TOOL_PATH:-}" ]; then
  read -ra tools <<<"$LEGION_TOOL_PATH"
  first=""
  for tool in "${tools[@]}"; do
    file=$(resolve "$tool")
    first+="${file%/*}:"
  done
  export PATH="$first$PATH"
fi
for variable in ${LEGION_TOOL_FILES:-}; do
  file=$(resolve "${!variable}")
  export "$variable=$file"
done
for variable in ${LEGION_TOOL_DIRS:-}; do
  file=$(resolve "${!variable}")
  export "$variable=${file%/*}"
done

exec "$@"
