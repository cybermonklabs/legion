#!/usr/bin/env bash
set -euo pipefail

output=$1
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
bun packages/claude-envoy/scripts/build.ts --out "$scratch/plugin" --reads "$output/build-reads.json"
tar --mtime=@0 -cf "$output/claude-envoy-built.tar" -C "$scratch/plugin" dist legion
