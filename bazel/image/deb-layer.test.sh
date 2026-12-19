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

# layer <case> <filters> <want>...: the layer deb-layer.sh writes under those filters holds exactly
# the wanted entries, each `<type> <name>` with a symlink's ` -> <target>`, the type the first
# character of `bsdtar -tv`'s mode.
layer() {
  local name=$1 filters=$2 out
  shift 2
  rm -f "$work/layer.tar.gz"
  if ! out=$(bash bazel/image/deb-layer.sh "$bsdtar" "$work/index.tsv" "$work/status" "$filters" \
    "$work/modes" "$work/layer.tar.gz" 2>&1); then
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

layer "the slim filters keep what dpkg keeps under /usr/share/doc/ and drop the man pages" "$slim" \
  'd ./' 'd ./usr/' 'd ./usr/bin/' '- ./usr/bin/pkg' 'd ./usr/share/' 'd ./usr/share/doc/' \
  'd ./usr/share/doc/empty/' 'd ./usr/share/doc/changelog-only/' 'd ./usr/share/doc/pkg/' \
  '- ./usr/share/doc/pkg/copyright' 'l ./usr/share/doc/pkg-dev -> pkg' 'd ./usr/share/man/'

printf '%s\n' 'path-exclude /usr/share/doc/*' 'path-include /usr/share/doc/pkg/' > "$work/slash"
layer "an include's trailing slash is dropped, and its path is matched as a string's start" "$work/slash" \
  'd ./' 'd ./usr/' 'd ./usr/bin/' '- ./usr/bin/pkg' 'd ./usr/share/' 'd ./usr/share/doc/' \
  'd ./usr/share/doc/pkg/' 'l ./usr/share/doc/pkg-dev -> pkg' 'd ./usr/share/man/' \
  'd ./usr/share/man/man1/' '- ./usr/share/man/man1/pkg.1.gz' 'l ./usr/share/man/man1/pkg-dev.1.gz -> pkg.1.gz'

printf '%s\n' 'path-exclude /usr/*' 'path-include /usr/share/doc/empty/' > "$work/broad"
layer "a directory an include keeps stays with the directories it is in, which a broader exclude drops" \
  "$work/broad" 'd ./' 'd ./usr/' 'd ./usr/share/' 'd ./usr/share/doc/' 'd ./usr/share/doc/empty/'

[ "$failures" = 0 ] || { echo "deb-layer.test.sh: $failures case(s) failed"; exit 1; }
echo "deb-layer.test.sh: every case passed"
