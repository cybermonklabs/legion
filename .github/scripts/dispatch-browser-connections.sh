#!/usr/bin/env bash
# The connections a Dispatch browser stack's Postgres must allow, as the calling step's output
# `connections`: testlimits.FullSizeServerConnections, which
# packages/envoy/internal/dispatch/store/cmd/connections prints. The multiprocess, embedder,
# ask-card and visual jobs of .github/workflows/dispatch-browser.yaml and the dispatch-two-builds
# job of .github/workflows/ci-job-dispatch-two-builds.yaml run it and hand the number to their
# stack (.github/ci-notes/dispatch-browser.md#postgres-connections). The binaries job
# keeps the same text inline: ci-caches.yaml's browser-binaries fill runs that step's text, which
# rule 17 of .github/scripts/ci_workflow_rules.py holds equal. It holds no number of its own, and
# fails, naming what it read, where the command prints anything but a positive whole number.
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../packages/envoy"
connections=$(go run ./internal/dispatch/store/cmd/connections)
[[ "$connections" =~ ^[1-9][0-9]*$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"; exit 1; }
echo "connections=$connections" >> "$GITHUB_OUTPUT"
