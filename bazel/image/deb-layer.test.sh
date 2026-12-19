#!/usr/bin/env bash
# Tests deb-layer.sh, deb_layer's action (bazel/image/dpkg.bzl), over a data tar it writes, against
# what dpkg installs of it under the same path filters. Under ./usr/share/doc/ the tar holds an empty
# directory, a directory that holds only a changelog, the package's directory with its copyright and
# a changelog, and pkg-dev, a symlink to that directory; under ./usr/share/man/man1/ a man page and a
# symlink to it; and ./usr/bin/pkg, which no filter names.
#
# Under the slim path filters of testdata/dpkg-filters, dpkg keeps every directory and symlink under
# /usr/share/doc/ that `path-exclude /usr/share/doc/*` drops, since `path-include
# /usr/share/doc/*/copyright` starts with /usr/share/doc/, and only the copyright of their files; and
# it keeps nothing that `path-exclude /usr/share/man/*` drops. Under `path-include
# /usr/share/doc/pkg/`, whose trailing slash dpkg drops, it keeps the package's directory and
# pkg-dev, which both start with /usr/share/doc/pkg, and none of their files. Under `path-exclude
# /usr/*` and `path-include /usr/share/doc/empty/`, it keeps that directory alone of what /usr/*
# drops, and the layer holds it with the directories it is in, which dpkg leaves as the base has
# them.
#
# Over two packages, a then b, that share ./, ./usr/ and ./usr/share/ and each ship
# ./usr/share/shared, the layer holds each path once: a directory as the first package gives it,
# since dpkg leaves a directory that exists as it is, and the file as the later package gives it,
# since dpkg overwrites a file of a package that a later one Replaces. a's ./lib/a/, which the
# merged-/usr rewrite names ./usr/lib/a/, and its own ./usr/lib/a/ are one directory too.
#
# Over package c, whose entries are root's as dpkg-deb writes them, modes gives a mode and an owner
# to ./etc/private/, a directory that holds a file, and a mode alone to the file ./usr/bin/c: the
# layer holds each path once, the directory with that mode and owner, ./usr/bin/c with that mode
# and its package's owner, and the directory's file as the package gives it.
#
# modes_file, read with modes, gives the directory that mode and owner from a line after a blank
# one, with modes giving ./usr/bin/c its mode, and the layer holds them as when modes gives both. A
# path modes and modes_file both name, a path modes_file names twice and each of four lines of
# another form are refused, naming the path or the line's number.
#
# Usage: deb-layer.test.sh <bsdtar> <path filters>, bsdtar as an rlocation path and the filters from
# the harness's root.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1 slim=$PWD/$2
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/deb-layer.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0

root=$work/root
mkdir -p "$root/usr/bin" "$root/usr/share/doc/empty" "$root/usr/share/doc/changelog-only" \
  "$root/usr/share/doc/pkg" "$root/usr/share/man/man1"
for file in usr/bin/pkg usr/share/doc/changelog-only/changelog.gz usr/share/doc/pkg/copyright \
  usr/share/doc/pkg/changelog.Debian.gz usr/share/man/man1/pkg.1.gz; do
  echo "$file" > "$root/$file"
done
ln -s pkg "$root/usr/share/doc/pkg-dev"
ln -s pkg.1.gz "$root/usr/share/man/man1/pkg-dev.1.gz"
"$bsdtar" -cf "$work/data.tar" --format=gnutar -C "$root" .
# deb-layer.sh reads no column of the index past the data tar's.
printf 'pkg\t1.0\t%s\tcontrol\n' "$work/data.tar" > "$work/index.tsv"
# The base holds base-files alone, so the layer holds pkg.
printf 'Package: base-files\nStatus: install ok installed\nVersion: 12.4\n' > "$work/status"
: > "$work/modes"
# The modes_file the layer reads, `-` for none.
modes_file=-

# layer <case> <index> <filters> <want>...: the layer deb-layer.sh writes from that index under
# those filters holds exactly the wanted entries, each `<type> <name>` with a symlink's
# ` -> <target>`, the type the first character of `bsdtar -tv`'s mode.
layer() {
  local name=$1 index=$2 filters=$3 out
  shift 3
  rm -f "$work/layer.tar.gz"
  if ! out=$(bash bazel/image/deb-layer.sh "$bsdtar" "$index" "$work/status" "$filters" \
    "$work/modes" "$modes_file" "$work/layer.tar.gz" 2>&1); then
    echo "FAIL: $name: deb-layer.sh failed: $out"
    failures=$((failures + 1))
    return
  fi
  "$bsdtar" -tvf "$work/layer.tar.gz" | awk '{
    entry = substr($1, 1, 1) " " $9
    if ($10 == "->") entry = entry " -> " $11
    print entry
  }' | LC_ALL=C sort > "$work/got"
  printf '%s\n' "$@" | LC_ALL=C sort > "$work/want"
  if out=$(diff "$work/want" "$work/got"); then
    echo "ok: $name"
  else
    echo "FAIL: $name: the layer differs from the wanted entries (< wanted only, > layer only):"
    echo "$out"
    failures=$((failures + 1))
  fi
}

layer "the slim filters keep what dpkg keeps under /usr/share/doc/ and drop the man pages" \
  "$work/index.tsv" "$slim" \
  'd ./' 'd ./usr/' 'd ./usr/bin/' '- ./usr/bin/pkg' 'd ./usr/share/' 'd ./usr/share/doc/' \
  'd ./usr/share/doc/empty/' 'd ./usr/share/doc/changelog-only/' 'd ./usr/share/doc/pkg/' \
  '- ./usr/share/doc/pkg/copyright' 'l ./usr/share/doc/pkg-dev -> pkg' 'd ./usr/share/man/'

printf '%s\n' 'path-exclude /usr/share/doc/*' 'path-include /usr/share/doc/pkg/' > "$work/slash"
layer "an include's trailing slash is dropped, and its path is matched as a string's start" \
  "$work/index.tsv" "$work/slash" \
  'd ./' 'd ./usr/' 'd ./usr/bin/' '- ./usr/bin/pkg' 'd ./usr/share/' 'd ./usr/share/doc/' \
  'd ./usr/share/doc/pkg/' 'l ./usr/share/doc/pkg-dev -> pkg' 'd ./usr/share/man/' \
  'd ./usr/share/man/man1/' '- ./usr/share/man/man1/pkg.1.gz' 'l ./usr/share/man/man1/pkg-dev.1.gz -> pkg.1.gz'

printf '%s\n' 'path-exclude /usr/*' 'path-include /usr/share/doc/empty/' > "$work/broad"
layer "a directory an include keeps stays with the directories it is in, which a broader exclude drops" \
  "$work/index.tsv" "$work/broad" \
  'd ./' 'd ./usr/' 'd ./usr/share/' 'd ./usr/share/doc/' 'd ./usr/share/doc/empty/'

# check <what> <command>...: the command passes.
check() {
  local what=$1
  shift
  if "$@"; then
    echo "ok: $what"
  else
    echo "FAIL: $what"
    failures=$((failures + 1))
  fi
}
# listed <mode> <name>: the last layer lists that entry once, with that mode.
listed() { [ "$("$bsdtar" -tvf "$work/layer.tar.gz" | awk -v name="$2" '$9 == name { print $1 }')" = "$1" ]; }
# holds <text> <name>: that entry of the last layer holds the text alone.
holds() { [ "$("$bsdtar" -xOf "$work/layer.tar.gz" "$2")" = "$1" ]; }
# owned <mode> <uid>:<gid> <name>: the last layer lists that entry once, with that mode and owner.
owned() {
  [ "$("$bsdtar" --numeric-owner -tvf "$work/layer.tar.gz" | awk -v name="$3" '$9 == name { print $1, $3 ":" $4 }')" = "$1 $2" ]
}
# refused <case> <index> <text>: deb-layer.sh fails on that index with no filters, and its output
# holds the text.
refused() {
  local name=$1 index=$2 text=$3 status=0 out
  out=$(bash bazel/image/deb-layer.sh "$bsdtar" "$index" "$work/status" - "$work/modes" \
    "$modes_file" "$work/layer.tar.gz" 2>&1) || status=$?
  if [ "$status" != 0 ] && [[ $out == *"$text"* ]]; then
    echo "ok: $name: $out"
  else
    echo "FAIL: $name: exit $status, and the output does not hold '$text': $out"
    failures=$((failures + 1))
  fi
}

for pkg in a b; do
  mkdir -p "$work/$pkg/usr/share"
  echo "$pkg" > "$work/$pkg/usr/share/shared"
  echo "$pkg" > "$work/$pkg/usr/share/$pkg"
done
mkdir -p "$work/a/lib/a" "$work/a/usr/lib/a"
chmod 0750 "$work/a/usr/share"
chmod 0755 "$work/b/usr/share"
"$bsdtar" -cf "$work/a.tar" --format=gnutar -C "$work/a" .
"$bsdtar" -cf "$work/b.tar" --format=gnutar -C "$work/b" .
printf 'a\t1.0\t%s\tcontrol\nb\t1.0\t%s\tcontrol\n' "$work/a.tar" "$work/b.tar" > "$work/two.tsv"
layer "the paths two packages share, and two names the rewrite joins, are each in the layer once" \
  "$work/two.tsv" - 'd ./' 'd ./usr/' 'd ./usr/lib/' 'd ./usr/lib/a/' 'd ./usr/share/' \
  '- ./usr/share/a' '- ./usr/share/b' '- ./usr/share/shared'
check "a directory two packages hold is as the first gives it" listed drwxr-x--- ./usr/share/
check "a file two packages hold is as the later gives it" holds b ./usr/share/shared

mkdir -p "$work/c/etc/private" "$work/c/usr/bin"
echo key > "$work/c/etc/private/key"
echo c > "$work/c/usr/bin/c"
"$bsdtar" -cf "$work/c.tar" --format=gnutar --uid 0 --gid 0 --uname root --gname root -C "$work/c" .
printf 'c\t1.0\t%s\tcontrol\n' "$work/c.tar" > "$work/c.tsv"
printf '/etc/private\t0710 101:102\n/usr/bin/c\t2755\n' > "$work/modes"
layer "each path modes names is in the layer once, and a moded directory's file stays" \
  "$work/c.tsv" - 'd ./' 'd ./etc/' 'd ./etc/private/' '- ./etc/private/key' 'd ./usr/' \
  'd ./usr/bin/' '- ./usr/bin/c'
check "a directory modes gives a mode and an owner has them" owned drwx--x--- 101:102 ./etc/private/
check "a file modes gives a mode alone has it and its package's owner" owned -rwxr-sr-x 0:0 ./usr/bin/c
check "a file in a moded directory has its package's mode and owner" owned -rw-r--r-- 0:0 ./etc/private/key
: > "$work/modes"

printf '/usr/bin/c\t2755\n' > "$work/modes"
printf '\n/etc/private\t0710 101:102\n' > "$work/modes.tsv"
modes_file=$work/modes.tsv
layer "the paths modes_file names, read with modes, are each in the layer once" \
  "$work/c.tsv" - 'd ./' 'd ./etc/' 'd ./etc/private/' '- ./etc/private/key' 'd ./usr/' \
  'd ./usr/bin/' '- ./usr/bin/c'
check "a directory modes_file gives a mode and an owner has them" owned drwx--x--- 101:102 ./etc/private/
check "a file modes gives a mode beside modes_file has it and its package's owner" owned -rwxr-sr-x 0:0 ./usr/bin/c
printf '/usr/bin/c\t0755\n' > "$work/modes.tsv"
refused "a path modes and modes_file both name is refused, naming it" "$work/c.tsv" \
  "modes and modes_file $work/modes.tsv both name /usr/bin/c"
: > "$work/modes"
printf '/etc/private\t0710\n/usr/bin/c\t0755\n/etc/private\t0700 0:0\n' > "$work/modes.tsv"
refused "a path modes_file names twice is refused, naming it" "$work/c.tsv" \
  "modes_file $work/modes.tsv names /etc/private on lines 1 and 3"
for line in '/etc/private 0710' '/etc/private\t0710 root:root' 'etc/private\t0710' '/etc/private\t0758'; do
  printf '/usr/bin/c\t2755\n%b\n' "$line" > "$work/modes.tsv"
  refused "the modes_file line '$line' is refused, naming its number" "$work/c.tsv" \
    "modes_file $work/modes.tsv line 2 is"
done
modes_file=-

[ "$failures" = 0 ] || { echo "deb-layer.test.sh: $failures case(s) failed"; exit 1; }
echo "deb-layer.test.sh: every case passed"
