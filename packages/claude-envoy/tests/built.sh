#!/usr/bin/env bash
set -euo pipefail

output=$1
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
bun packages/claude-envoy/scripts/build.ts --out "$scratch/claude-envoy" --reads "$output/build-reads.json"
bun packages/claude-envoy/scripts/build.ts --codex-out "$scratch/codex-envoy" --dist "$scratch/claude-envoy/dist"
tar -cf "$output/claude-envoy-built.tar" -C "$scratch/claude-envoy" dist legion
tar -cf "$output/claude-envoy-host-plugins.tar" -C "$scratch" claude-envoy codex-envoy
