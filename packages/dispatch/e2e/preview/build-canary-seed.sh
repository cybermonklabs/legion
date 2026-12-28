#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
  build-loader)
    if [[ $# == 2 && $2 == /* && -f $2/packages/envoy/cmd/going-eval/main.go ]]; then
      exec go -C "$2/packages/envoy" build -o "$2/packages/envoy/going-eval" ./cmd/going-eval
    fi
    ;;
  finalize)
    if [[ $# == 4 ]]; then
      exec python3 -B "$(dirname -- "${BASH_SOURCE[0]}")/finalize_canary_seed.py" "${@:2}"
    fi
    ;;
esac
printf '%s\n' 'Usage: build-canary-seed.sh build-loader <absolute-runtime>' \
  '       build-canary-seed.sh finalize <runtime> <source-checkout> <expected-head>' >&2
exit 2
