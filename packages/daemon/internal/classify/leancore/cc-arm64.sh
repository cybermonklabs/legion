#!/usr/bin/env bash
# packages/daemon/internal/classify/leancore/cc-arm64.sh
#
# A C compiler for linux/arm64 made of the host Lean toolchain's clang and lld, for cross-building
# the leanclassify Go build (CGO_ENABLED=1 GOARCH=arm64 CC=cc-arm64.sh) and the Lean package's C.
#   LEAN_ARM64  an aarch64 Lean toolchain (lean-<version>-linux_aarch64): its freestanding headers,
#               compiler-rt builtins and crtbegin/crtend, and libunwind for libc++abi
#   ARM64_SYSROOT  a directory holding usr/aarch64-linux-gnu/{include,lib}: glibc's headers and
#               libraries for aarch64 (Ubuntu's libc6-dev-arm64-cross, libc6-arm64-cross and
#               linux-libc-dev-arm64-cross, unpacked with dpkg-deb -x; nothing is installed)
set -euo pipefail
host="$(cd "$(dirname "$0")" && "$HOME/.elan/bin/lean" --print-prefix)"
: "${LEAN_ARM64:?the aarch64 Lean toolchain directory}"
: "${ARM64_SYSROOT:?the directory holding usr/aarch64-linux-gnu}"
gnu="$ARM64_SYSROOT/usr/aarch64-linux-gnu"
args=(--target=aarch64-unknown-linux-gnu --sysroot="$ARM64_SYSROOT" -nostdinc
	-isystem "$LEAN_ARM64/include/clang" -isystem "$gnu/include" -resource-dir "$LEAN_ARM64/lib/clang/23")
link=1
for a in "$@"; do
	case "$a" in -c | -E | -S | -M | -MM) link=0 ;; esac
done
if [ "$link" = 1 ]; then
	exec "$host/bin/clang" "${args[@]}" -fuse-ld=lld --rtlib=compiler-rt -B "$gnu/lib" -L "$gnu/lib" "$@" \
		-Wl,-Bstatic -L "$LEAN_ARM64/lib" -lunwind -Wl,-Bdynamic
fi
exec "$host/bin/clang" "${args[@]}" "$@"
