#!/usr/bin/env bash
# The launcher of //packages/dispatch:e2e_leg_rows, which shard-owed.sh runs from each shard job
# that sees every full-lane target's uploaded row lists. It places the target's pinned Bun first
# on PATH through //bazel/tools:with_tools, as e2e_report_merge does, then runs
# `packages/dispatch/e2e/tools/leg-rows.ts#usage` over <rows-dir> and <leg>..., unchanged. The tool
# imports only its own modules, e2e/leg-rows.ts and e2e/tools/workflow-command.ts, and Bun's
# built-ins, so this target needs no workspace install.
set -euo pipefail

runfiles=${RUNFILES_DIR:-$0.runfiles}
if [ -z "${DISPATCH_LEG_ROWS_TOOLS:-}" ]; then
  export RUNFILES_DIR=$runfiles DISPATCH_LEG_ROWS_TOOLS=1
  exec "$runfiles/_main/bazel/tools/with_tools" "$0" "$@"
fi

# Bazel starts binaries in their runfiles tree. A relative rows directory belongs to the caller.
if [ "$#" -gt 0 ] && [[ $1 != /* ]]; then
  set -- "${BUILD_WORKING_DIRECTORY:-$PWD}/$1" "${@:2}"
fi
exec bun "$runfiles/_main/packages/dispatch/e2e/tools/leg-rows.ts" "$@"
