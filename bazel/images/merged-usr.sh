#!/usr/bin/env bash
# The package layer of debian_layers (bazel/images/debian.bzl) for a base whose top-level
# directories <tops> are symlinks into /usr. A layer member under one of them would replace the
# base's symlink with a directory, and with /lib goes the dynamic loader that /usr/lib64 reaches
# through it, so every such member moves into /usr. The build stops where the packages ship a member
# and its /usr twin that differ, or a top-level <top> other than a directory or the base's own
# `usr/<top>` symlink, rather than letting one of them win.
#
# Usage: merged-usr.sh <bsdtar> <tops> <packages.tar> <out.tar>   (<tops> space-separated)
set -euo pipefail
tar=$1 in=$3 out=$4
read -r -a tops <<<"$2"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
"$tar" -xf "$in" -C "$work"

refused=0
refuse() {
  echo "merged-usr.sh: $in: $*" >&2
  refused=1
}
for top in "${tops[@]}"; do
  member="$work/$top"
  if [ -L "$member" ]; then
    [ "$(readlink "$member")" = "usr/$top" ] || refuse "$top links to $(readlink "$member"), not the base's usr/$top"
  elif [ -e "$member" ] && [ ! -d "$member" ]; then
    refuse "$top is neither a directory nor the base's usr/$top symlink"
  elif [ -d "$member" ]; then
    while IFS= read -r -d '' path; do
      name=${path#"$work/"}
      twin="$work/usr/$name"
      [ -e "$twin" ] || [ -L "$twin" ] || continue
      if [ -L "$path" ] || [ -L "$twin" ]; then
        { [ -L "$path" ] && [ -L "$twin" ] && [ "$(readlink "$path")" = "$(readlink "$twin")" ]; } ||
          refuse "$name and usr/$name are different links"
      elif [ -d "$path" ] || [ -d "$twin" ]; then
        { [ -d "$path" ] && [ -d "$twin" ]; } || refuse "only one of $name and usr/$name is a directory"
      elif ! cmp -s "$path" "$twin"; then
        refuse "$name and usr/$name have different contents"
      fi
    done < <(find "$member" -mindepth 1 -print0)
  fi
done
[ "$refused" = 0 ]

# S leaves symlink targets as the packages wrote them. A hard link's target is a member name, which
# each rule rewrites too (bsdtar's default), so a hard link follows its target into /usr. A rule
# whose result is empty drops the member: the base's own `usr/<top>` symlink, checked above.
moves=()
for top in "${tops[@]}"; do
  moves+=(-s ",^\./$top/,./usr/$top/,S" -s ",^$top/,usr/$top/,S" -s ",^\./$top\$,,S" -s ",^$top\$,,S")
done
"$tar" -cf "$out" "${moves[@]}" "@$in"
