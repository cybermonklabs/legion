#!/usr/bin/env bash
# Envoy's vet entry point: Go still loads packages, runs analyzers, and owns the action cache.
# The adapter omits only vet's deprecated, no-effect tags flag from its flag handshake, so
# identical package inputs can reuse Go's vet actions across build-tag configurations.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
# GO_VET_NATIVE_TOOL_FOR_TEST is for go-vet.test.sh alone; no workflow sets it.
native=${GO_VET_NATIVE_TOOL_FOR_TEST:-$(go env GOTOOLDIR)/vet}
if [ ! -f "$native" ] || [ ! -x "$native" ]; then
  echo "::error::go-vet: native vet tool is missing or not executable: $native" >&2
  exit 1
fi
GO_VET_NATIVE_TOOL=$(cd "$(dirname "$native")" && printf '%s/%s\n' "$(pwd -P)" "$(basename "$native")")
GO_VET_ENTRY_POINT="$script_dir/$(basename "${BASH_SOURCE[0]}")"
export GO_VET_NATIVE_TOOL GO_VET_ENTRY_POINT
exec go vet "-vettool=$script_dir/go-vettool.sh" "$@"
