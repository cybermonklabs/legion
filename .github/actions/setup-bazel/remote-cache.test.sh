#!/usr/bin/env bash
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [ -n "${TEST_TMPDIR:-}" ]; then
  export GOCACHE="$TEST_TMPDIR/gocache"
fi
REMOTE_CACHE_SCRIPT="$script_dir/remote-cache.sh" GOWORK=off GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v "$script_dir/testdata/remote-cache_test.go"
