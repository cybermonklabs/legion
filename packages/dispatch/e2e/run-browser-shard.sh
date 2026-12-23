#!/usr/bin/env bash
set -euo pipefail
unset GITHUB_WORKSPACE
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT=${DISPATCH_E2E_WITNESS_SOURCE_COMMIT:-${GITHUB_SHA:-}}
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=${TMPDIR:?the Bun runner must supply a private temporary directory}
fi
export GIO_USE_NETWORK_MONITOR=base
exec "$@"
