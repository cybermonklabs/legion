#!/usr/bin/env bash
# //packages/dispatch:e2e_creation_hold_daemons: case 8 of the check c-rolling-deploy
# (e2e/creation-hold-daemons.multiprocess.e2e.ts), on two processes of this build serving this
# tree's web app. e2e/playwright.config.ts runs that file only in a run that names it
# (DISPATCH_E2E_CREATION_HOLD_DAEMONS=1), so the multiprocess shards leave it out. Each of its rows
# starts both processes again on a 60 s declaration period and a one-second heartbeat itself
# (`startProcess`, e2e/process-control.ts), so the target sets neither.
#
# The stack's Postgres starts from the PostgreSQL 18 tree the target declares: its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). The traces go to the target's
# undeclared outputs.
#
# Run from packages/dispatch, as the target runs it (bazel/bun/runner.sh, directory
# packages/dispatch), after .github/scripts/dispatch-browser-built-inputs.sh has exported the built
# programs.
set -euo pipefail

: "${PGBIN:?e2e/creation-hold-daemons-run.sh starts the stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_creation_hold_daemons}

export DISPATCH_E2E_CREATION_HOLD_DAEMONS=1
exec bun run e2e:multiprocess:run -- --output "$output" --workers=1 creation-hold-daemons.multiprocess
