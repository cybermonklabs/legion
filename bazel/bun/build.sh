#!/usr/bin/env bash
# The action of bun_build (bazel/bun/defs.bzl): runs a package script, or a command, in a copy of
# the files the target declares and copies the directory it writes into the target's output
# directory.
#
# Usage (the rule writes it):
#   build.sh <bun> <bun-checkout.sh> <install.tar> <directory> <script> <out_dir> <output> <files> <contracts> [<command>...]
# <bun> is the pinned Bun; <bun-checkout.sh> and <install.tar> the declared install's publisher
# and archive (@bun_checkout//:install, with its install.sha256, members.txt and workspaces.txt);
# <directory> the one, from the root, the script runs in; <script> the package script, or empty
# for the <command> that runs instead; <out_dir> the directory, from <directory>, the script
# writes; <output> the declared directory it goes to; <files> a file listing every declared input,
# one path from the execution root a line; <contracts> the generation action's tree
# (//packages/contracts:generated) when the target names one, else empty, whose files go onto the
# copy's root under their paths, writable, before the script runs.
#
# The script, or the command, runs on the Bun runtime (`bun --bun run`, or the pinned Bun first on
# PATH), and `node` on PATH is the same Bun, as in
# the image build of the web app (packages/envoy/docker/Dockerfile builds it in the oven/bun image,
# whose `node` is a link to bun): a Node from the host would be an input no key holds.
#
# The install is published inside the copy: a bundler resolves each module to its real path and
# writes that path, relative to the root, into the build (Vite's source maps), so an install
# outside the copy would put this machine's output base in the bytes.
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
directory=$4
script=$5
out_dir=$6
output=$PWD/$7
files=$8
contracts=${9:+$PWD/$9}

work=$(mktemp -d "$PWD/bun-build.XXXXXX")
# A package can ship a directory without its write bit, which rm needs to empty it.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
if [ -n "$contracts" ]; then
  cp -RL "$contracts/." "$ws/"
  (cd "$contracts" && find . -mindepth 1 -print0) | (cd "$ws" && xargs -0 chmod u+w)
fi

bash "$publisher" publish "$install" "$ws"

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

if [[ -n "$script" ]]; then
  (cd "$ws/$directory" && "$bun" --bun run "$script")
else
  (($# > 9)) || {
    echo "build.sh: no script and no command to run" >&2
    exit 2
  }
  (cd "$ws/$directory" && "${@:10}")
fi
[ -d "$ws/$directory/$out_dir" ] || {
  echo "build.sh: ${script:+bun run $script}${script:-${*:10}} wrote no $directory/$out_dir" >&2
  exit 1
}
mkdir -p "$output"
cp -R "$ws/$directory/$out_dir/." "$output/"
