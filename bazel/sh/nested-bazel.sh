#!/usr/bin/env bash
# The Bazel command of a test that asks Bazel about the tree it runs in: bazel/test-inventory.sh,
# .github/scripts/ci-bazel-jobs.test.sh and .github/scripts/check-image-trigger-paths.sh, as their
# targets of the lint configuration run them (each passes this file as BAZEL). The Bazel that runs
# the test holds its server's lock until the test ends, so a `bazel` the test starts with that
# server's output base would wait for it for ever. This one runs a server of its own, in an output
# base of its own beside the user's caches, the same for every test of one checkout, so the second
# test that asks finds the graph loaded; the server leaves when it has been idle for two minutes.
#
# It reads what the user's Bazel reads: the target inherits HOME, so ~/.bazelrc names the
# repository caches (in CI, those .github/actions/setup-bazel restores), and BAZELISK_HOME,
# BAZELISK_VERIFY_SHA256 and BUN_INSTALL_CACHE_DIR, so bazelisk runs the Bazel setup-bazel put in
# its cache and the Bun install repository reads the restored install cache. A query refuses a
# MODULE.bazel.lock it would rewrite, as a CI command does (.bazelrc's ci configuration): the
# checkout is the outer Bazel's too.
#
# Usage (as BAZEL): nested-bazel.sh <command> [<argument>...]
set -euo pipefail

# The workspace, as Bazel finds it: the nearest directory upward that holds MODULE.bazel.
root=$(pwd -P)
while [ ! -f "$root/MODULE.bazel" ]; do
  [ "$root" != / ] || { echo "nested-bazel.sh: no MODULE.bazel at or above $(pwd -P)" >&2; exit 2; }
  root=$(dirname "$root")
done
base="${XDG_CACHE_HOME:-${HOME:?the target inherits HOME}/.cache}/legion-nested-bazel/$(printf '%s' "$root" | sha256sum | cut -c1-16)"
command=${1:?usage: nested-bazel.sh <command> [<argument>...]}
shift
case $command in
  query | cquery | aquery) set -- --lockfile_mode=error "$@" ;;
esac
exec bazel --output_base="$base" --max_idle_secs=120 "$command" "$@"
