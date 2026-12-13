#!/usr/bin/env bash
# The action of bun_build (bazel/bun/defs.bzl): runs a package script in a copy of the files the
# target declares and copies the directory the script writes into the target's output directory.
#
# Usage (the rule writes it):
#   build.sh <bun> <@bun_deps package.json> <directory> <script> <out_dir> <output> <files>
# <bun> is the pinned Bun; <directory> the one, from the root, the script runs in; <out_dir> the
# directory, from <directory>, the script writes; <output> the declared directory it goes to;
# <files> a file listing every declared input, one path from the execution root a line.
#
# The script runs on the Bun runtime (`bun --bun run`), and `node` on PATH is the same Bun, as in
# the image build of the web app (packages/envoy/docker/Dockerfile builds it in the oven/bun image,
# whose `node` is a link to bun): a Node from the host would be an input no key holds.
#
# The install's store is placed inside the copy, hard-linked where the filesystem allows it, as
# bazel/bun/runner.sh's --store-in-copy places it: a bundler resolves each module to its real path
# and writes that path, relative to the root, into the build (Vite's source maps), so a store
# outside the copy would put this machine's output base in the bytes.
set -euo pipefail

bun=$(readlink -f "$1")
deps=$(dirname "$(readlink -f "$2")")
directory=$3
script=$4
out_dir=$5
output=$PWD/$6
files=$7

work=$(mktemp -d "$PWD/bun-build.XXXXXX")
# The store's files are hard links to the install's own, so only the copy's directories, which
# are new, have their mode changed before the copy is removed.
trap 'find "$work" -type d -exec chmod u+w {} + 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

mkdir -p "$ws/node_modules"
cp -al "$deps/node_modules/.bun" "$ws/node_modules/.bun" 2>/dev/null || {
  rm -rf "$ws/node_modules/.bun"
  cp -a "$deps/node_modules/.bun" "$ws/node_modules/.bun"
}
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

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

(cd "$ws/$directory" && "$bun" --bun run "$script")
[ -d "$ws/$directory/$out_dir" ] || {
  echo "build.sh: bun run $script wrote no $directory/$out_dir" >&2
  exit 1
}
mkdir -p "$output"
cp -R "$ws/$directory/$out_dir/." "$output/"
