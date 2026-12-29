#!/usr/bin/env bash
set -euo pipefail

skeleton=$1
root=$TEST_TMPDIR/module
mkdir -p "$root"
cp -R -- "$skeleton/." "$root/"
chmod -R u+w -- "$root"
install -m 0644 -- go.mod go.sum "$root/"
cd "$root"
if ! go mod tidy -diff; then
  echo 'go mod tidy failed, or would change go.mod or go.sum as the diff above shows: run it at the repository root and commit its changes.' >&2
  exit 1
fi
