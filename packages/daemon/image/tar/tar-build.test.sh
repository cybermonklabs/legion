#!/usr/bin/env bash
# tar-build.test.sh INSTALLED SUITE_INSTALLED SYSROOT NM READELF: the checks of the worker image's
# GNU tar build.
#
# INSTALLED is :gnu_tar's install folder, SUITE_INSTALLED :gnu_tar_suite's, and SYSROOT the musl
# sysroot both link against (:musl's install folder), each a path from the runfiles root; NM and
# READELF are the musl toolchain's programs, as runfiles locations. Each check prints one line,
# `tar_build_test: CHECK pass` or `tar_build_test: CHECK fail: <why>`:
#   one-binary    INSTALLED/usr/bin/tar has the sha256 of SUITE_INSTALLED/usr/bin/tar, so the
#                 suite tested the bytes the image ships
#   no-openat2    INSTALLED/config.h leaves HAVE_OPENAT2 undefined, so tar calls gnulib's openat2,
#                 not a C library's
#   gnulib-openat2  NM lists ` T openat2` in the binary: gnulib's openat2 is linked in
#   static-pie    READELF shows a position-independent executable (type DYN) with no program
#                 interpreter and no needed library, the kind of binary today's image ships
#   sysroot-libc  the link map INSTALLED/tar.map loads libc.a, rcrt1.o, crti.o and crtn.o from
#                 SYSROOT/usr/lib and no file of those names from anywhere else, so the binary
#                 links the musl musl_version_test holds to its source row, not the toolchain's own
#   sysroot-headers  INSTALLED/tar.Po, the dependency file of src/tar.c, names features.h, which
#                 every musl header includes, only under SYSROOT/usr/include
# It exits 0 when every check passes, 1 when one fails, and 2 for a wrong argument.
set -u
LC_ALL=C
export LC_ALL

if [ "$#" -ne 5 ]; then
  echo "usage: tar-build.test.sh INSTALLED SUITE_INSTALLED SYSROOT NM READELF" >&2
  exit 2
fi
installed=$1
suite=$2
sysroot=$3
nm=$TEST_SRCDIR/$4
readelf=$TEST_SRCDIR/$5
tar_bin=$installed/usr/bin/tar

failed=0
pass() { echo "tar_build_test: $1 pass"; }
fail() {
  echo "tar_build_test: $1 fail: $2"
  failed=1
}

for file in "$tar_bin" "$suite/usr/bin/tar" "$installed/config.h" "$installed/tar.map" "$installed/tar.Po"; do
  if [ ! -f "$file" ]; then
    echo "tar_build_test: $file is missing" >&2
    exit 2
  fi
done

shipped=$(sha256sum < "$tar_bin")
tested=$(sha256sum < "$suite/usr/bin/tar")
if [ "$shipped" = "$tested" ]; then
  pass one-binary
else
  fail one-binary ":gnu_tar's tar is ${shipped%% *}, :gnu_tar_suite's ${tested%% *}"
fi

if grep -qxF '/* #undef HAVE_OPENAT2 */' "$installed/config.h"; then
  pass no-openat2
else
  fail no-openat2 "config.h holds no '/* #undef HAVE_OPENAT2 */' line: $(grep -F HAVE_OPENAT2 "$installed/config.h" || echo 'it names HAVE_OPENAT2 nowhere')"
fi

if symbols=$("$nm" "$tar_bin"); then
  if grep -qE ' T openat2$' <<< "$symbols"; then
    pass gnulib-openat2
  else
    fail gnulib-openat2 "nm lists no ' T openat2'"
  fi
else
  fail gnulib-openat2 "nm exited non-zero"
fi

header=$("$readelf" -hW "$tar_bin") || header=
segments=$("$readelf" -lW "$tar_bin") || segments=
dynamic=$("$readelf" -dW "$tar_bin") || dynamic=
if [ -z "$header" ] || [ -z "$segments" ]; then
  fail static-pie "readelf could not read the binary"
elif ! grep -qE '^ *Type: +DYN ' <<< "$header"; then
  fail static-pie "its type is not DYN: $(grep -E '^ *Type:' <<< "$header")"
elif grep -qE '^ *INTERP ' <<< "$segments"; then
  fail static-pie "it names a program interpreter"
elif grep -qF '(NEEDED)' <<< "$dynamic"; then
  fail static-pie "it needs $(grep -F '(NEEDED)' <<< "$dynamic" | tr -s ' ' | tr '\n' ';')"
else
  pass static-pie
fi

# The map's lines `LOAD <path>` name each file the linker read, by the path it found it at.
loads=$(sed -n 's/^LOAD //p' "$installed/tar.map")
missing=
stray=
seen=
while IFS= read -r path; do
  name=${path##*/}
  case $name in
  libc.a | crt1.o | rcrt1.o | Scrt1.o | crti.o | crtn.o)
    case $path in
    */"$sysroot"/usr/lib/"$name") seen="$seen $name " ;;
    *) stray="$stray $path" ;;
    esac
    ;;
  esac
done <<< "$loads"
for name in libc.a rcrt1.o crti.o crtn.o; do
  case $seen in
  *" $name "*) ;;
  *) missing="$missing $name" ;;
  esac
done
if [ -n "$missing" ]; then
  fail sysroot-libc "the link map does not load$missing from $sysroot/usr/lib"
elif [ -n "$stray" ]; then
  fail sysroot-libc "the link map loads$stray, outside $sysroot/usr/lib"
else
  pass sysroot-libc
fi

found=0
stray=
for path in $(tr -d '\\:' < "$installed/tar.Po"); do
  case $path in
  */features.h)
    case $path in
    */"$sysroot"/usr/include/features.h) found=1 ;;
    *) stray="$stray $path" ;;
    esac
    ;;
  esac
done
if [ -n "$stray" ]; then
  fail sysroot-headers "tar.c read$stray, outside $sysroot/usr/include"
elif [ "$found" -eq 0 ]; then
  fail sysroot-headers "tar.c read no features.h from $sysroot/usr/include"
else
  pass sysroot-headers
fi

exit "$failed"
