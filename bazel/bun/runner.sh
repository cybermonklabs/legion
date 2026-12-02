#!/usr/bin/env bash
# The runner of the Bun test targets (bazel/bun/defs.bzl): runs Bun in a copy of the files the
# target declares, so a file it does not declare is not there and the read fails.
#
# A copy and not the runfiles tree: Bun resolves a module to its real path, and a runfiles entry
# is a link into the source tree, so in the runfiles tree every import reads the checkout and the
# sandbox holds nothing (dispatch://INFRA-6699's research, Part 4). The copy's real paths stay
# in $TEST_TMPDIR/ws.
#
# Usage (the macros write it): runner.sh <bun> <@bun_deps package.json> <package> <bun args...>
# The first two are runfiles paths; the package is the directory, from the root, Bun runs in.
set -euo pipefail

bun="$TEST_SRCDIR/$1"
deps=$(dirname "$(readlink -f "$TEST_SRCDIR/$2")")
package=$3
shift 3

ws="$TEST_TMPDIR/ws"
mkdir -p "$ws/node_modules"
cp -RL "$TEST_SRCDIR/_main/." "$ws/"

# node_modules of the install (bazel/bun/repositories.bzl). Its links are relative: those into
# the store (node_modules/.bun) reach the install through the one link below, and the links of
# workspace packages land on the copy, which holds a workspace's files only where the target
# declares them.
ln -s "$deps/node_modules/.bun" "$ws/node_modules/.bun"
for entry in "$deps"/node_modules/* "$deps"/node_modules/.[!.]*; do
  [ -e "$entry" ] || [ -L "$entry" ] || continue
  [ "$(basename "$entry")" = .bun ] && continue
  cp -a "$entry" "$ws/node_modules/"
done
while IFS= read -r workspace; do
  [ -d "$deps/$workspace/node_modules" ] || continue
  mkdir -p "$ws/$workspace"
  cp -a "$deps/$workspace/node_modules" "$ws/$workspace/"
done < "$deps/workspaces.txt"

export HOME="$TEST_TMPDIR/home"
export TMPDIR="$TEST_TMPDIR"
export BUN_INSTALL_CACHE_DIR="$TEST_TMPDIR/bun-cache"
export DO_NOT_TRACK=1
export NO_COLOR=1
# A package script that runs `bun` runs this Bun, the one .bun-version pins.
PATH="$(dirname "$bun"):$PATH"
export PATH
mkdir -p "$HOME"

cd "$ws/$package"
exec "$bun" "$@"
