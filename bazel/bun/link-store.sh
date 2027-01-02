#!/usr/bin/env bash
set -euo pipefail

if (($# != 2)); then
  echo "usage: link-store.sh MEMBERS DEST
Link the install store that a build action unpacked beside MEMBERS (@bun_checkout//:members.txt,
bazel/bun/store.bzl) into the tree DEST: DEST/node_modules links the store's .bun and copies its
other entries, and each member, a workspace's node_modules, is copied to its place under DEST.
bazel/bun/runner.sh runs it for a Bun test, and bazel/tools/with-tools.sh for bun_checkout_store." >&2
  exit 2
fi
members=$1 dest=$2
store=$(readlink -e "${members%/*}/store/.root") || {
  echo "link-store.sh: no declared install store beside $members" >&2
  exit 2
}
store=${store%/*}
mkdir -p "$dest/node_modules"
entries=()
for entry in "$store"/node_modules/* "$store"/node_modules/.[!.]*; do
  [ -e "$entry" ] || [ -L "$entry" ] || continue
  if [ "${entry##*/}" = .bun ]; then
    ln -s "$entry" "$dest/node_modules/.bun"
  else
    entries+=("$entry")
  fi
done
[ "${#entries[@]}" = 0 ] || cp -a -- "${entries[@]}" "$dest/node_modules/"
while IFS= read -r member; do
  [ -n "$member" ] && [ "$member" != node_modules ] || continue
  mkdir -p "$dest/${member%/*}"
  cp -a -- "$store/$member" "$dest/${member%/*}/"
done <"$members"
