#!/usr/bin/env bash
# The run identity has already been read. The shard runner must use the
# declared workspace, even when the nightly job passes its checkout and temp
# paths. Preserve the nightly report layout with the Bun runner's writable temp.
set -euo pipefail
unset GITHUB_WORKSPACE
# The witness rows (e2e/witness/run.ts) record the commit they ran from, and the declared copy
# holds no git history: they name GITHUB_SHA, which the run identity reader exports from a CI
# job's identity file, as e2e/multiprocess-witness-run.sh does.
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT=${DISPATCH_E2E_WITNESS_SOURCE_COMMIT:-${GITHUB_SHA:-}}
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=${TMPDIR:?the Bun runner must supply a private temporary directory}
fi
exec "$@"
