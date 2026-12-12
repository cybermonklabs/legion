#!/usr/bin/env bash
# Run from the repository root; pass the completed dashboard artifact's directory.
set -euo pipefail

from=$1
if [ -e packages/dispatch/web/dist ]; then
  echo "::error::packages/dispatch/web/dist exists before $from is placed there"
  exit 1
fi
mv "$from" packages/dispatch/web/dist
