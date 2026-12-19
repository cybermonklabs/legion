#!/bin/sh
# tar-src.sh TREE WRAPPER VERSION ORIG DEBIAN APPLY_PATCHES PATCHES AUTOCONF AUTOMAKE MAKE M4 BSDTAR:
# the one action of :tar_src (tar_src.bzl). It writes into the directory TREE GNU tar's source as the
# image builds it, with its build system and its test suite regenerated, and to WRAPPER a configure
# that runs TREE's own.
#
# ORIG and DEBIAN are Ubuntu's two source files of tar VERSION; APPLY_PATCHES is
# packages/daemon/docker/tar/apply-patches.sh and PATCHES the folder of the patches it applies after
# Ubuntu's series; AUTOCONF and AUTOMAKE are the folders of GNU autoconf's and automake's unpacked
# sources; MAKE and M4 are the make and m4 of rules_foreign_cc's toolchains, and BSDTAR the bsdtar of
# tar.bzl's, which unpacks the two source files.
#
# It unpacks ORIG, then DEBIAN into it, checks that debian/changelog's first line names VERSION,
# and applies the patches. It builds autoconf and installs it into a prefix of its own scratch
# folder, puts that prefix's bin first on PATH, since automake's configure stops without a working
# autoconf there, then builds and installs automake into the same prefix. Both bake that prefix
# into the programs they install, so they run only from it, and so only within this action. In
# the patched source it runs `AUTOPOINT=true autoreconf -f -i`, configure with the host's C
# compiler, `make -C tests testsuite`, which rebuilds the suite from the patched .at files, and
# `make distclean`, which removes every result of configure and keeps the suite, and it deletes
# each autom4te.cache, which records this action's paths. The host's perl and cc run here, as each
# rules_foreign_cc build takes its shell from the host; nothing they write stays in TREE.
#
# rules_foreign_cc takes the folder of WRAPPER and TREE as the source root of the tar targets, copies
# it and runs WRAPPER there, so configure runs in TREE's copy. Bazel leaves the folders of a tree
# output read-only, and the copy keeps their modes, so WRAPPER makes its copy writable first.
#
# Each step writes its output to a log, and a failed step prints its log's last 100 lines.
# Exit status: 0 when TREE and WRAPPER are written, 1 when a step fails, 2 for a wrong argument.
set -eu
umask 022
LC_ALL=C
export LC_ALL

if [ "$#" -ne 12 ]; then
  echo "usage: tar-src.sh TREE WRAPPER VERSION ORIG DEBIAN APPLY_PATCHES PATCHES AUTOCONF AUTOMAKE MAKE M4 BSDTAR" >&2
  exit 2
fi
# The paths are relative to the execution root, and the steps below change directory.
abs() {
  case $1 in
  /*) printf '%s\n' "$1" ;;
  *) printf '%s/%s\n' "$PWD" "$1" ;;
  esac
}
tree=$(abs "$1")
wrapper=$(abs "$2")
version=$3
orig=$(abs "$4")
debian=$(abs "$5")
apply_patches=$(abs "$6")
patches=$(abs "$7")
autoconf_src=$(abs "$8")
automake_src=$(abs "$9")
shift 9
make=$(abs "$1")
M4=$(abs "$2")
export M4
bsdtar=$(abs "$3")

work=$(mktemp -d "${TMPDIR:-/tmp}/tar-src.XXXXXX")
trap 'rm -rf "$work"' EXIT
logs=$work/logs
mkdir "$logs" "$work/autoconf" "$work/automake" "$work/source"
failed() {
  echo "tar_src: $1 failed; the last 100 lines of its output:" >&2
  tail -n 100 "$logs/$2" >&2
  exit 1
}

prefix=$work/prefix
(cd "$work/autoconf" && "$autoconf_src/configure" --prefix="$prefix" && "$make" && "$make" install) \
  > "$logs/autoconf" 2>&1 || failed "autoconf's build" autoconf
PATH=$prefix/bin:$PATH
export PATH
(cd "$work/automake" && "$automake_src/configure" --prefix="$prefix" && "$make" && "$make" install) \
  > "$logs/automake" 2>&1 || failed "automake's build" automake

"$bsdtar" -xf "$orig" -C "$work/source"
set -- "$work"/source/*
if [ "$#" -ne 1 ] || [ ! -d "$1" ]; then
  echo "tar_src: the upstream tarball holds $# top-level entries, not one folder" >&2
  exit 1
fi
src=$1
"$bsdtar" -xf "$debian" -C "$src"
changelog=$(sed -n 1p "$src/debian/changelog")
case $changelog in
"tar ($version) "*) ;;
*)
  echo "tar_src: the first line of debian/changelog, '$changelog', does not name the pinned version $version" >&2
  exit 1
  ;;
esac
sh "$apply_patches" "$src" "$patches" > "$logs/patches" 2>&1 || failed apply-patches.sh patches

(cd "$src" && AUTOPOINT=true autoreconf -f -i) > "$logs/autoreconf" 2>&1 || failed 'autoreconf -f -i' autoreconf
(cd "$src" && ./configure) > "$logs/configure" 2>&1 || failed configure configure
"$make" -C "$src/tests" testsuite > "$logs/testsuite" 2>&1 || failed 'make -C tests testsuite' testsuite
"$make" -C "$src" distclean > "$logs/distclean" 2>&1 || failed 'make distclean' distclean
find "$src" -name autom4te.cache -prune -exec rm -rf {} +

cp -R "$src/." "$tree"
cat > "$wrapper" << 'EOF'
#!/bin/sh
cd "$(dirname "$0")/tree" && chmod -R u+w . && exec ./configure "$@"
EOF
chmod 0755 "$wrapper"
