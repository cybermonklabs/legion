#!/usr/bin/env bash
# Diagnostic only: check the .olean of the module named by this target.
set -eu
module=${1:?module name required}
relative=${module//./\/}
output="${TEST_SRCDIR:?}/${TEST_WORKSPACE:?}/packages/daemon/internal/core/lean/.lake/build/lib/lean/${relative}.olean"
if [[ ! -f "$output" ]]; then
  printf 'missing compiled module %s at %s\n' "$module" "$output" >&2
  exit 1
fi
printf 'compiled module %s\n' "$module"
