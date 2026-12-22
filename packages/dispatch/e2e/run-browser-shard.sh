#!/usr/bin/env bash
# The run identity has already been read. The shard runner must use the
# declared workspace, even when the nightly job passes its checkout and temp
# paths. Preserve the nightly report layout with the Bun runner's writable temp.
set -euo pipefail
unset GITHUB_WORKSPACE
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=${TMPDIR:?the Bun runner must supply a private temporary directory}
fi
exec "$@"
