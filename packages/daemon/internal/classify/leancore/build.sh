#!/usr/bin/env bash
# packages/daemon/internal/classify/leancore/build.sh
#
# Builds the Lean implementation of the classify head-and-settlement fold, checks its theorems
# (`lake build` builds both libraries of lakefile.toml), and lays out dist/, which the
# leanclassify Go build links (lean_cgo.go's #cgo lines read only ${SRCDIR}/leancore/dist):
#   dist/include/lean   lean.h of the toolchain
#   dist/lib/*.a        libleanclassify.a (this package's C, compiled) and the toolchain's static
#                       runtime: libInit, libleanrt, libc++, libc++abi, libgmp, libuv
# The implementation imports Init alone, so neither libLean nor libleancpp is linked.
#
# Usage: build.sh                       for the host, from `lake build`'s own archive
#        LEAN_ARM64=<aarch64 toolchain> ARM64_SYSROOT=<dir> build.sh
#                                       for linux/arm64: the same C, compiled by cc-arm64.sh, and
#                                       that toolchain's runtime archives
set -euo pipefail
cd "$(dirname "$0")"
export PATH="$HOME/.elan/bin:$PATH"
lake build
host="$(lean --print-prefix)"
prefix="${LEAN_ARM64:-$host}"
rm -rf dist
mkdir -p dist/lib dist/include
ln -s "$prefix/include/lean" dist/include/lean
for archive in lib/lean/libInit.a lib/lean/libleanrt.a lib/libc++.a lib/libc++abi.a lib/libgmp.a lib/libuv.a; do
	ln -s "$prefix/$archive" dist/lib/
done
if [ -z "${LEAN_ARM64:-}" ]; then
	ln -s "$PWD/.lake/build/lib/libleancore_Classify.a" dist/lib/libleanclassify.a
	exit 0
fi
# The modules of the Classify library, as lake's own archive holds them.
mkdir -p dist/obj
for module in Classify Classify/Types Classify/Settle Classify/Heads Classify/Run Classify/Json Classify/Wire; do
	./cc-arm64.sh -O3 -DNDEBUG -fPIC -fvisibility=hidden -ffunction-sections -fdata-sections -fstack-clash-protection \
		-ffp-contract=off -I "$prefix/include" -c ".lake/build/ir/$module.c" -o "dist/obj/${module//\//_}.o"
done
"$host/bin/llvm-ar" rcs dist/lib/libleanclassify.a dist/obj/*.o
