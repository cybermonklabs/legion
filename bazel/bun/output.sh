#!/usr/bin/env bash
# The action of bun_output (bazel/bun/defs.bzl): runs a command in a copy of the files the target
# declares, with the workspace's install published into the copy as bun_build's build.sh publishes
# it, and gives the command the target's output directory as its last argument.
#
# Usage (the rule writes it):
#   output.sh <bun> <bun-checkout.sh> <install.tar> <files> <output> <generated> <command>...
# <bun> is the pinned Bun; <bun-checkout.sh> and <install.tar> the declared install's publisher
# and archive (@bun_checkout//:install, with its install.sha256, members.txt and workspaces.txt);
# <files> a file listing every declared input, one path from the execution root a line; <output>
# the declared directory, from the execution root. <generated> is a list of generated files,
# with execroot path and workspace path separated by a tab, or empty. The command runs from the
# copy's root, with PATH, HOME and TMPDIR as build.sh gives a package script, and each program
# BUN_OUTPUT_TOOLS names (paths from the execution root, space-separated) first on PATH under its own
# name. The output directory lies outside the copy, which the plugin packs
# (scripts/e2e/lib/pack-plugin.sh) and claude-envoy's build (scripts/build.ts --out) each require
# of the directory they write.
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
files=$4
output=$PWD/$5
generated=$6
shift 6

work=$(mktemp -d "$PWD/bun-output.XXXXXX")
# A package can ship a directory without its write bit, which rm needs to empty it.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
if [[ -n "$generated" ]]; then
  while IFS=$'\t' read -r input relative; do
    mkdir -p -- "$(dirname -- "$ws/$relative")"
    cp -L -- "$input" "$ws/$relative"
  done < "$generated"
fi

bash "$publisher" publish "$install" "$ws"

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
for tool in ${BUN_OUTPUT_TOOLS:-}; do ln -s "$(readlink -f "$tool")" "$work/bin/${tool##*/}"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

(cd "$ws" && "$@" "$output")
if [ -z "$(ls -A "$output")" ]; then
  echo "output.sh: $* wrote nothing into $output" >&2
  exit 1
fi
