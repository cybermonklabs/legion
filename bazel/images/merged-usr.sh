#!/usr/bin/env bash
# The package layer of debian_layers (bazel/images/debian.bzl) for a base whose /bin, /sbin, /lib
# and /lib64 are symlinks into /usr. A layer that holds one of them as a directory replaces the
# base's symlink, and with /lib goes the dynamic loader that /usr/lib64 reaches through it, so every
# member under them, and every hard link to such a member, moves into /usr. A member whose /usr twin
# the packages also ship with other contents stops the build rather than letting one of them win.
#
# Usage: merged-usr.sh <bsdtar> <packages.tar> <out.tar>
set -euo pipefail
tar=$1 in=$2 out=$3

twins=$("$tar" --format=mtree --options='!all,!use-set,type,link' -cf - "@$in" |
  awk '
    $1 ~ /^\.\// {
      described = ""
      for (field = 2; field <= NF; field++) described = described " " $field
      member[$1] = described
    }
    END {
      for (path in member) {
        if (path !~ /^\.\/(bin|sbin|lib|lib64)\/./ || member[path] ~ /type=dir/) continue
        twin = "./usr/" substr(path, 3)
        if (twin in member && member[twin] !~ /type=dir/) print path "\t" twin "\t" member[path] "\t" member[twin]
      }
    }')

refused=0
while IFS=$'\t' read -r path twin described twin_described; do
  [ -n "$path" ] || continue
  if [ "$described" != "$twin_described" ]; then
    differ=1
  elif [[ "$described" == *type=file* ]]; then
    [ "$("$tar" -xOf "$in" "$path" | sha256sum)" = "$("$tar" -xOf "$in" "$twin" | sha256sum)" ] && differ=0 || differ=1
  else
    differ=0
  fi
  if [ "$differ" = 1 ]; then
    echo "merged-usr.sh: $in ships $path ($described ) and $twin ($twin_described ) with different contents" >&2
    refused=1
  fi
done <<<"$twins"
[ "$refused" = 0 ] || exit 1

moves=()
for top in bin sbin lib lib64; do
  moves+=(-s ",^\./$top/,./usr/$top/," -s ",^\./$top\$,./usr/$top,")
done
"$tar" -cf "$out" "${moves[@]}" "@$in"
