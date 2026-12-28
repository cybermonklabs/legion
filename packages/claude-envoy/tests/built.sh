#!/usr/bin/env bash
set -euo pipefail

output=$1
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
bun packages/claude-envoy/scripts/build.ts --out "$scratch/plugin" --reads "$output/build-reads.json"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner --mode='u=rwX,go=rX,ug-s' \
  -cf "$output/claude-envoy-built.tar" -C "$scratch/plugin" dist legion
