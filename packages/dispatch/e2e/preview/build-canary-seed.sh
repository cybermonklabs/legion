#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 4 || $1 != finalize ]]; then
  printf '%s\n' 'Usage: build-canary-seed.sh finalize <runtime> <source-checkout> <expected-head>' >&2
  exit 2
fi

exec python3 -B "$(dirname -- "${BASH_SOURCE[0]}")/finalize_canary_seed.py" "${@:2}"
