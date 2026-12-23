#!/usr/bin/env bash
set -euo pipefail

for manifest in packages/claude-envoy/package.json \
  packages/claude-envoy/.claude-plugin/plugin.json \
  packages/claude-envoy/.omp-plugin/plugin.json \
  packages/claude-envoy/codex/package.json \
  packages/claude-envoy/codex/.codex-plugin/plugin.json; do
  jq --arg v "$VERSION" '.version = $v' "$manifest" > tmp.json
  mv tmp.json "$manifest"
done

contract=$(bash scripts/daemon-contract.sh)
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract' \
  packages/claude-envoy/package.json > tmp.json
mv tmp.json packages/claude-envoy/package.json
