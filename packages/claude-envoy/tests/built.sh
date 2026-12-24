#!/usr/bin/env bash
set -euo pipefail

output=$1
bun packages/claude-envoy/scripts/build.ts --out "$output/plugin" --reads "$output/build-reads.json"
tar -cf "$output/claude-envoy-built.tar" -C "$output/plugin" dist legion
