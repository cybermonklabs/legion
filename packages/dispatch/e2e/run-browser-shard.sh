#!/usr/bin/env bash
set -euo pipefail
unset GITHUB_WORKSPACE
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=${TMPDIR:?the Bun runner must supply a private temporary directory}
fi
export GIO_USE_NETWORK_MONITOR=base
exec "$@"
