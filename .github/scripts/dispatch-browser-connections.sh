#!/usr/bin/env bash
# Run in packages/envoy, the calling step's working-directory, and append the validated
# connections output to GITHUB_OUTPUT using that step's environment.
# The binaries job keeps its copy inline: ci_workflow_rules.py pairs that text with its cache fill.
# why: .github/ci-notes/dispatch-browser.md#why-the-two-process-job-reads-its-stacks-connection-limit-in-a-step-of-its-own
set -e

connections=$(go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"; exit 1; }
echo "connections=$connections" >> "$GITHUB_OUTPUT"
