#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"

ln -sfn ../../../../packages/dispatch/node_modules "$SCRIPT_DIR/node_modules"
exec bash "$SCRIPT_DIR/rig.sh" -- \
  bash -c 'cd "$1/packages/dispatch" && bunx playwright test --config "$2/playwright.config.ts" screenshots.spec.ts' \
  screenshots "$ROOT" "$SCRIPT_DIR"
