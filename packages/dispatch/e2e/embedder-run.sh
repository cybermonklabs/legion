#!/usr/bin/env bash
# //packages/dispatch:e2e_embedder: the bar's two tiers against a counting embedder, the
# search-tiers rows in the chromium project (`bun run e2e:embedder:run`, which sets
# DISPATCH_E2E_EMBEDDER=fake).
#
# The stack's Postgres starts from the PostgreSQL 18 tree the target declares: its tool sets PGBIN
# (bazel/tools/defs.bzl, postgresql_server), which this script hands the harness as
# DISPATCH_E2E_PG_BIN (e2e/harness-postgres.ts's binaries provider). The run's traces go to the
# target's undeclared outputs, beside the JSON report e2e/playwright.config.ts writes there.
#
# TZ=UTC: with no TZ, Chromium, Bun and the stack's servers read the machine's /etc/localtime for
# their local time; under it they read the UTC zone, whose bytes the declared Chromium's
# host-runtime.json holds (bazel/chromium.bzl).
#
# DISPATCH_E2E_GROUP_BROKER=0: the target declares no e2e/broker-approval.e2e.ts, so its run starts
# no real secrets broker, as a shard group's run that holds no such spec does
# (.github/scripts/dispatch-browser-shard-suite.sh); without it the harness reads that spec's path
# in the copy the target runs in, which does not hold it (e2e/harness-real-broker.ts).
#
# e2e/name-files.sh runs it with the declared name files over /etc/hosts and /etc/resolv.conf,
# which on the machine name its own host name and name servers (the script's header says why).
#
# Its Chromium preloads e2e/chromium-netlink.c, as every Chromium of the browser suite does
# (e2e/chromium-network.ts). The target's sandbox has a loopback alone, where Chromium would read
# navigator.onLine as false, which changes how a page recovers from a failed script download
# (web/src/features/shell/DeploymentResilience.tsx); refused its NETLINK_ROUTE socket, it reads
# navigator.onLine as true.
#
# Run from packages/dispatch, as the target runs it (bazel/bun/runner.sh, directory
# packages/dispatch), after .github/scripts/dispatch-browser-built-inputs.sh has exported the built
# programs.
set -euo pipefail

: "${PGBIN:?e2e/embedder-run.sh starts the stack from the PostgreSQL tree PGBIN names, which the postgresql_server tool sets}"
export DISPATCH_E2E_PG_BIN=$PGBIN TZ=UTC DISPATCH_E2E_GROUP_BROKER=0
echo "e2e/embedder-run.sh: the stack's Postgres starts from $DISPATCH_E2E_PG_BIN" >&2
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
output=${output:-e2e/test-results/e2e_embedder}

exec e2e/name-files.sh bun run e2e:embedder:run -- --output "$output"
