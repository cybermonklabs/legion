#!/usr/bin/env bash
# Capture the existing service launcher and readiness producer, not a pilot measurement.
# Usage: bash bazel/seaweedfs/capture-readiness.sh --weed <verified-pinned-weed> \
#   --ready <built-seaweedready> --out <empty-owned-directory>
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
exec go -C "$root/packages/envoy" run ./internal/tests3/cmd/capturereadiness "$root" "$(pwd -P)" "$@"
