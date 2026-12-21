#!/usr/bin/env bash
# packages/envoy/image/accounts.sh: the layer of the account files a Debian image's
# `groupadd -r <name> && useradd -r -g <name> <name>` leaves over its base. Each of /etc/passwd,
# /etc/group, /etc/shadow and /etc/gshadow is the base's file with the account's line appended,
# and its backup (/etc/passwd- and the others) is the base's file, as shadow's tools keep the
# content they replaced; each at the base file's owner and mode, root and the shadow group's for
# the two shadow files. The shadow line's last change is the day of the base's own root line, so
# no build date enters the image, and its password is locked (!), as useradd leaves it.
#
# Usage: accounts.sh <bsdtar> <name> <uid> <gid> <home> <shell> <passwd> <group> <shadow> <gshadow> <out>
# Writes <out>, an uncompressed tar of the eight files, or exits 1 naming the base file that lacks
# what it reads (the root line of shadow, the shadow group) or the name the base already holds.
set -euo pipefail

if [ $# -ne 11 ]; then
  echo "usage: accounts.sh <bsdtar> <name> <uid> <gid> <home> <shell> <passwd> <group> <shadow> <gshadow> <out>" >&2
  exit 2
fi
bsdtar=$1 name=$2 uid=$3 gid=$4 home=$5 shell=$6 passwd=$7 group=$8 shadow=$9 gshadow=${10} out=${11}

for file in "$passwd" "$group"; do
  if grep -q "^$name:" "$file"; then
    echo "accounts.sh: the base's $file already names $name" >&2
    exit 1
  fi
done
day=$(awk -F: '$1 == "root" { print $3 }' "$shadow")
shadow_gid=$(awk -F: '$1 == "shadow" { print $3 }' "$group")
if [ -z "$day" ] || [ -z "$shadow_gid" ]; then
  echo "accounts.sh: the base's shadow file names no root line with a last change ($day), or its group file no shadow group ($shadow_gid)" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
append() { # <base file> <line> <written file>
  cat "$1" >"$3"
  printf '%s\n' "$2" >>"$3"
}
append "$passwd" "$name:x:$uid:$gid::$home:$shell" "$work/passwd"
append "$group" "$name:x:$gid:" "$work/group"
append "$shadow" "$name:!:$day::::::" "$work/shadow"
append "$gshadow" "$name:!::" "$work/gshadow"

entry() { # <path> <gid> <mode> <contents>
  echo "./etc/$1 type=file uid=0 gid=$2 mode=$3 time=0 contents=$4"
}
{
  echo '#mtree'
  entry passwd 0 0644 "$work/passwd"
  entry passwd- 0 0644 "$passwd"
  entry group 0 0644 "$work/group"
  entry group- 0 0644 "$group"
  entry shadow "$shadow_gid" 0640 "$work/shadow"
  entry shadow- "$shadow_gid" 0640 "$shadow"
  entry gshadow "$shadow_gid" 0640 "$work/gshadow"
  entry gshadow- "$shadow_gid" 0640 "$gshadow"
} >"$work/layer.mtree"
"$bsdtar" -cf "$out" --format=gnutar "@$work/layer.mtree"
