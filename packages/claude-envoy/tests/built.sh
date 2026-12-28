#!/usr/bin/env bash
set -euo pipefail

output=$1
bun packages/claude-envoy/scripts/build.ts --out "$output/plugin"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner --mode='u=rwX,go=rX,ug-s' \
  -cf "$output/claude-envoy-built.tar" -C "$output/plugin" dist legion
