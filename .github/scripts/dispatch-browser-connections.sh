#!/usr/bin/env bash
# The connections each stack's Postgres must allow, written to the step's output as
# connections=<n>, which the job's browser step passes to e2e/harness-postgres.ts as
# DISPATCH_E2E_PG_CONNECTIONS. internal/dispatch/store/cmd/connections in packages/envoy prints the
# number (testlimits.FullSizeServerConnections); a print that is no positive whole number fails the
# step and names what the command printed.
#
# Who runs it: the step "Read the connections the <job> stack's Postgres must allow" of the
# multiprocess, embedder, ask-card and visual jobs of .github/workflows/dispatch-browser.yaml;
# .github/ci-notes/dispatch-browser.md#postgres-connections says why the read is a step of its own.
# The binaries job's step of the same read keeps its text inline: ci-caches.yaml's browser-binaries
# fill runs that step's text as written (rule 17 of .github/scripts/check-workflow-files.sh).
#
# Run from the repository root, with $GITHUB_OUTPUT set:
#   .github/scripts/dispatch-browser-connections.sh
set -euo pipefail

cd packages/envoy
connections=$(go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"; exit 1; }
echo "connections=$connections" >> "$GITHUB_OUTPUT"
