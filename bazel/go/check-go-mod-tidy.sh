#!/usr/bin/env bash
set -euo pipefail

diff=$1/tidy.diff
if ! cmp -s -- "$diff" /dev/null; then
  cat -- "$diff" >&2
  echo 'go mod tidy would change go.mod or go.sum as the diff above shows: run it at the repository root and commit its changes.' >&2
  exit 1
fi
