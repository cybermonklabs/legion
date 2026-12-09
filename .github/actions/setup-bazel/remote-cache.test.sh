#!/usr/bin/env bash
# Exercise the reader with owned native fixture processes.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REMOTE_CACHE_SCRIPT="$script_dir/remote-cache.sh" GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v "$script_dir/testdata/remote-cache_test.go"
