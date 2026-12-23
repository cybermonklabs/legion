#!/usr/bin/env bash
set -euo pipefail
umask 022

output=$1
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
bun packages/claude-envoy/scripts/build.ts --out "$scratch/claude"
bun packages/claude-envoy/scripts/build.ts --codex-out "$scratch/codex" --dist "$scratch/claude/dist"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner \
  -cf "$output/host-plugins.tar" -C "$scratch" claude codex
