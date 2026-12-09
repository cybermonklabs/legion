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
#                      has no node_modules, the declared install.tar is extracted and staged
#                      beside the checkout. Complete workspace installs are published before
#                      the root by LEGION_RENAME_ONLY, with no cross-mount copy fallback.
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
  archive="${LEGION_BUN_CHECKOUT_INSTALL%/*}/install.tar"
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  exec 9>/tmp/legion-checkout-install.lock
  flock 9
  if [ ! -e "$root/node_modules" ] && [ ! -L "$root/node_modules" ]; then
    deps=$(mktemp -d "${TMPDIR:-/tmp}/bun-install.XXXXXX")
    staged=$(mktemp -d "$root/../.node_modules.XXXXXX")
    trap 'rm -rf "$staged" "$deps"' EXIT
    tar -xf "$archive" -C "$deps"
    mkdir -m 700 "$staged/node_modules"
    cp -a "$deps/node_modules/." "$staged/node_modules/"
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
    rm -rf "$staged" "$deps"
    trap - EXIT
  fi
  exec 9>&-
fi

exec "$@"
