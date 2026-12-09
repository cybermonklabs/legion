#!/usr/bin/env bash
# Exercise the actual run-under script beside the unchanged Bun version walk.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
: "${LEGION_RENAME_ONLY:?declare or supply the compiled rename-only executable}"
WITH_TOOLS_SCRIPT="${WITH_TOOLS_SCRIPT:-$script_dir/with-tools.sh}" \
  CHECKOUT_SOURCE_ROOT="$script_dir/../.." GOFLAGS="${GOFLAGS:--p=1}" \
  exec go test -count=1 -v "$script_dir/testdata/with-tools_test.go" "$@"
