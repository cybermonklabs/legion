#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd)"

for tool in asciinema tmux ffmpeg ffprobe; do
  command -v "$tool" >/dev/null || { echo "walkthrough: $tool is required on PATH" >&2; exit 1; }
done

ln -sfn ../../../../packages/dispatch/node_modules "$SCRIPT_DIR/node_modules"
exec bash "$SCRIPT_DIR/rig.sh" -- \
  bash -c 'cd "$1/packages/dispatch" && bunx playwright test --config "$2/playwright.config.ts" walkthrough.record.ts' \
  walkthrough "$ROOT" "$SCRIPT_DIR"
