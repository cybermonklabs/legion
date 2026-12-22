#!/bin/sh
# The cc tool's C compiler (defs.bzl): the pinned `zig cc`, for this machine's CPU and glibc 2.28,
# so headers, glibc stubs and the linker come from the Zig archive and no host C toolchain answers.
# with-tools.sh names this file in CC and CXX, and the Zig binary in LEGION_ZIG.
set -eu
case $(uname -m) in
  x86_64) target=x86_64-linux-gnu.2.28 ;;
  aarch64) target=aarch64-linux-gnu.2.28 ;;
  *)
    echo "zig-cc.sh: no Zig target for the CPU $(uname -m)" >&2
    exit 2
    ;;
esac
cache=${TEST_TMPDIR:?zig-cc.sh runs under bazel test, which sets TEST_TMPDIR}/zig-cache
export ZIG_GLOBAL_CACHE_DIR="$cache/global" ZIG_LOCAL_CACHE_DIR="$cache/local"
exec "${LEGION_ZIG:?the cc tool names the Zig binary in LEGION_ZIG}" cc -target "$target" "$@"
