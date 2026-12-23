#!/usr/bin/env bash
set -euo pipefail

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
bun scripts/build.ts --out "$scratch/plugin"
LEGION_TEST_DISPATCH_BUNDLE="$scratch/plugin/dist/dispatch.js" \
  bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-dispatch-tool.test.ts "$@"
