#!/bin/sh
set -eu
case $(uname -m) in
  x86_64) target=x86_64-linux-gnu.2.28 ;;
  aarch64) target=aarch64-linux-gnu ;;
  *)
    echo "zig-cc.sh: no Zig target for the CPU $(uname -m)" >&2
    exit 2
    ;;
esac
# with-tools.sh seeds $cache/global for a test that names the go_stdlib_cgo tool.
cache=${TEST_TMPDIR:?zig-cc.sh runs under bazel test, which sets TEST_TMPDIR}/zig-cache
export ZIG_GLOBAL_CACHE_DIR="$cache/global" ZIG_LOCAL_CACHE_DIR="$cache/local"
exec "${LEGION_ZIG:?the cc tool names the Zig binary in LEGION_ZIG}" cc -target "$target" "$@"
