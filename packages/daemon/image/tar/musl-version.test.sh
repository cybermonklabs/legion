#!/usr/bin/env bash
# musl-version.test.sh SYSROOT VERSION_FILE AR: whether the musl that GNU tar links is the release
# whose COPYRIGHT the image's notices ship.
#
# SYSROOT is the musl sysroot tar links against (:musl's install folder), a path from the runfiles
# root; VERSION_FILE, the musl source row's version (@musl_source//:version), and AR, the musl
# toolchain's ar, are runfiles locations. The version is read from the library itself: musl's
# build compiles its source's VERSION file into src/internal/version.c, whose object in
# SYSROOT/usr/lib/libc.a (version.o, or version.lo where musl's CFLAGS ask for position-independent
# code) holds it as its one string of the form <digits>.<digits>.<digits>.
# It prints `musl_version_test: pass (<version>)`, or a line saying what differs, and exits 0 when
# the two versions are one, 1 when they differ or the library holds no one version, and 2 for a
# wrong argument.
set -uo pipefail
LC_ALL=C
export LC_ALL

if [ "$#" -ne 3 ]; then
  echo "usage: musl-version.test.sh SYSROOT VERSION_FILE AR" >&2
  exit 2
fi
libc=$1/usr/lib/libc.a
expected=$(cat "$TEST_SRCDIR/$2") || exit 2
ar=$TEST_SRCDIR/$3

member=$("$ar" t "$libc" | grep -xE 'version\.l?o')
case $member in
'' | *$'\n'*)
  echo "musl_version_test: $libc holds no one version object: '${member//$'\n'/ }'" >&2
  exit 1
  ;;
esac
if ! object=$("$ar" p "$libc" "$member" | tr -c '[:print:]' '\n'); then
  echo "musl_version_test: $ar could not read $member of $libc" >&2
  exit 1
fi
found=$(grep -xE '[0-9]+\.[0-9]+\.[0-9]+' <<< "$object" | sort -u)
case $found in
'' | *$'\n'*)
  echo "musl_version_test: $member of $libc holds no one version: '${found//$'\n'/ }'" >&2
  exit 1
  ;;
esac
if [ "$found" != "$expected" ]; then
  echo "musl_version_test: tar links musl $found, but the musl source row, whose COPYRIGHT the notices ship, is $expected" >&2
  exit 1
fi
echo "musl_version_test: pass ($found)"
