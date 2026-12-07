#!/usr/bin/env bash
# Reads the connections a harness stack's Postgres must allow, for each job of
# .github/workflows/dispatch-browser.yaml that starts its stack on the runner and passes the
# number to its browser step as DISPATCH_E2E_PG_CONNECTIONS
# (.github/ci-notes/dispatch-browser.md#why-the-two-process-job-reads-its-stacks-connection-limit-in-a-step-of-its-own).
# The binaries job's step keeps the same text inline: rule 17 of
# .github/scripts/ci_workflow_rules.py holds that step to the text ci-caches.yaml's fill runs.
#
# Who runs it:
#
#   ../../.github/scripts/dispatch-browser-connections.sh   (from packages/envoy)
#
# It runs `go run ./internal/dispatch/store/cmd/connections`, refuses an answer that is not a
# positive whole number, and writes it as the step's output `connections` to $GITHUB_OUTPUT,
# which the runner sets for every step.
set -euo pipefail

connections=$(go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"; exit 1; }
echo "connections=$connections" >> "$GITHUB_OUTPUT"
