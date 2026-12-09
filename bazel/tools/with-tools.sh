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
#   LEGION_BUN_CHECKOUT_INSTALL
#                      (a variable of LEGION_TOOL_FILES) @bun_deps' install_fields.json, for a
#                      target that runs in the checkout on its node_modules: where the checkout
#                      has no node_modules, the install's is placed there first, as
#                      bazel/bun/runner.sh places it in its copy (the top level copied, its store
#                      linked, and each workspace's own), under a lock, so the targets that start
#                      at once place it once. Staging is beside the checkout, so repository walks
#                      cannot enter a directory being published by LEGION_RENAME_ONLY.
#                      A checkout that has node_modules (a developer's own install) keeps them.
#   LEGION_RENAME_ONLY (a variable of LEGION_TOOL_FILES) the compiled rename-only executable;
#                      publication refuses mount boundaries without copying into final paths.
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

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  deps=$(dirname "$(readlink -f "$LEGION_BUN_CHECKOUT_INSTALL")")
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  exec 9>/tmp/legion-checkout-install.lock
  flock 9
  if [ ! -e "$root/node_modules" ] && [ ! -L "$root/node_modules" ]; then
    # One owned sibling holds every incomplete copy, outside both repository walks.
    staged=$(mktemp -d "$root/../.node_modules.XXXXXX")
    trap 'rm -rf "$staged"' EXIT
    mkdir -m 700 "$staged/node_modules"
    ln -s "$deps/node_modules/.bun" "$staged/node_modules/.bun"
    for entry in "$deps"/node_modules/* "$deps"/node_modules/.[!.]*; do
      [ -e "$entry" ] || [ -L "$entry" ] || continue
      [ "${entry##*/}" = .bun ] && continue
      cp -a "$entry" "$staged/node_modules/"
    done
    workspaces=()
    while IFS= read -r workspace; do
      if [ -d "$deps/$workspace/node_modules" ] &&
        [ ! -e "$root/$workspace/node_modules" ] && [ ! -L "$root/$workspace/node_modules" ]; then
        mkdir -p "$staged/workspaces/$workspace"
        cp -a "$deps/$workspace/node_modules" "$staged/workspaces/$workspace/"
        workspaces+=("$workspace")
      fi
    done < "$deps/workspaces.txt"
    for workspace in "${workspaces[@]}"; do
      "$LEGION_RENAME_ONLY" "$staged/workspaces/$workspace/node_modules" "$root/$workspace/node_modules"
    done
    "$LEGION_RENAME_ONLY" "$staged/node_modules" "$root/node_modules"
    rm -rf "$staged"
    trap - EXIT
  fi
  exec 9>&-
fi

exec "$@"
