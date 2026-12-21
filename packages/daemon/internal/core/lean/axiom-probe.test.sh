#!/usr/bin/env bash
set -euo pipefail
proof=${TEST_SRCDIR:?}/_main/packages/daemon/internal/core/lean/.lake/build/lib/lean/Cores/Close/TaskHeads.olean
[[ -s $proof ]] || { printf 'No compiled proof at %s\n' "$proof" >&2; exit 1; }
