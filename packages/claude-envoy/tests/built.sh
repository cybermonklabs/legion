#!/usr/bin/env bash
set -euo pipefail

output=$1
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
CLAUDE_ENVOY_BUILD_READS=$output/build-reads.json bun packages/claude-envoy/scripts/build.ts --out "$scratch/plugin"
tar -cf "$output/claude-envoy-built.tar" -C "$scratch/plugin" dist legion
