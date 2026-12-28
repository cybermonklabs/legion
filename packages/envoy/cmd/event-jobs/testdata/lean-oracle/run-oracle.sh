#!/bin/sh
set -eu
: "${LEAN_SYSROOT:?set LEAN_SYSROOT to the pinned Lean toolchain directory}"
source_dir=$(dirname "$0")
if [ "${1:-}" = "--hash-tokens" ]; then
    exec "$LEAN_SYSROOT/bin/lean" --root="$source_dir" "$source_dir/HashTokens.lean"
fi
exec "$LEAN_SYSROOT/bin/lean" -j 4 --root="$source_dir" --run "$source_dir/Oracle.lean" "$@"
