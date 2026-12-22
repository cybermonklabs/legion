#!/usr/bin/env bash
# //packages/dispatch:e2e_multiprocess_witness: the two-process witness file's rows outside witness
# mode (e2e/concurrent-witness.multiprocess.e2e.ts), with both processes serving this tree's web
# app. e2e/playwright.config.ts runs that file only in a run that names it
# (DISPATCH_E2E_TWO_PROCESS_WITNESS=1) or in witness mode.
#
# Each record names the commit it ran from (e2e/witness/run.ts): DISPATCH_E2E_WITNESS_SOURCE_COMMIT
# where the caller names one (--test_env), else GITHUB_SHA, the commit of the run that executes it,
# which packages/dispatch/e2e/tools/dispatch-browser-run-identity.sh exports from the job's identity file outside
# the test's key. The copy of the declared files the target runs in holds no git history, so a run
# with neither records the missing commit as an error.
#
# The stack's Postgres starts from the PostgreSQL 18 tree the target declares: its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). The traces go to the target's
# undeclared outputs.
#
# Its Chromium preloads e2e/chromium-netlink.c, as every Chromium of the browser suite does
# (e2e/chromium-network.ts). The target's sandbox has a loopback alone, where Chromium would read
# navigator.onLine as false, which changes how a page recovers from a failed script download
# (web/src/features/shell/DeploymentResilience.tsx); refused its NETLINK_ROUTE socket, it reads
# navigator.onLine as true.
#
# Run from packages/dispatch, as the target runs it (bazel/bun/runner.sh, directory
# packages/dispatch), after packages/dispatch/e2e/tools/dispatch-browser-built-inputs.sh has exported the built
# programs.
set -euo pipefail

: "${PGBIN:?e2e/multiprocess-witness-run.sh starts the stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT=${DISPATCH_E2E_WITNESS_SOURCE_COMMIT:-${GITHUB_SHA:-}}
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_multiprocess_witness}

export DISPATCH_E2E_TWO_PROCESS_WITNESS=1
exec bun run e2e:multiprocess:run -- --output "$output" concurrent-witness.multiprocess
