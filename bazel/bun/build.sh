#!/usr/bin/env bash
# The action twin of runner.sh, for a bun_build target (bazel/bun/defs.bzl): copies the files the
# target declares into a directory of its own, links the install's node_modules into it as
# runner.sh does, and runs one command there that writes the target's one output.
#
# Usage (the macro writes it):
#   build.sh <bun> <@bun_deps package.json> <directory> <output> <file...> -- <command...>
# The directory is the one, from the root, the command runs in. Each @OUT@ in the command becomes
# the output's absolute path. A command whose first word is `bun` runs the pinned Bun.
set -euo pipefail
bun=$(readlink -f "$1")
deps_manifest=$2
directory=$3
out="$PWD/$4"
shift 4
ws=$(mktemp -d "${TMPDIR:-/tmp}/bun-build.XXXXXX")
trap 'rm -rf -- "$ws"' EXIT
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  mkdir -p "$ws/$(dirname "$1")"
  cp -L "$1" "$ws/$1"
  shift
done
[ "$#" -gt 1 ] || { echo "build.sh: no command after --" >&2; exit 2; }
shift

# The install's node_modules (bazel/bun/repositories.bzl), linked as runner.sh links it.
deps=$(dirname "$(readlink -f "$deps_manifest")")
mkdir -p "$ws/node_modules"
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

export HOME="$ws/.home" BUN_INSTALL_CACHE_DIR="$ws/.bun-cache" DO_NOT_TRACK=1 NO_COLOR=1
mkdir -p "$HOME" "$ws/.bin"
ln -s "$bun" "$ws/.bin/bun"
export PATH="$ws/.bin:$PATH"
command=("$@")
[ "${command[0]}" = bun ] && command[0]=$bun
command=("${command[@]//@OUT@/$out}")
cd "$ws/$directory"
"${command[@]}"
