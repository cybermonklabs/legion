#!/usr/bin/env bash
# Reads the connection limit a browser job's Postgres must allow and hands it to the job's later
# steps as the step output `connections`, which the browser step passes the harness as
# DISPATCH_E2E_PG_CONNECTIONS.
#
# Who runs it: the step "Read the connections the <job> stack's Postgres must allow" of the
# two-process, verified GitHub, embedder, ask-card and visual jobs of
# .github/workflows/dispatch-browser.yaml, from packages/envoy, outside the browser step's budget
# (.github/ci-notes/dispatch-browser.md#postgres-connections). It takes no argument. The binaries
# job runs the same three lines inline, since rule 17 of check-workflow-files.sh holds that step's
# text to the browser-binaries fill's.
#
# The number is internal/dispatch/store/cmd/connections' (testlimits.FullSizeServerConnections),
# and anything else it prints fails the step by name rather than reaching the harness.
#
# It is a script so that the five jobs share one body and the workflow file stays under the byte
# limit .github/scripts/check-workflow-files.sh holds it to (.github/ci-notes/README.md).
#
# Run from packages/envoy, with $GITHUB_OUTPUT set: ../../.github/scripts/dispatch-browser-connections.sh
set -euo pipefail

connections=$(go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"; exit 1; }
echo "connections=$connections" >> "$GITHUB_OUTPUT"
