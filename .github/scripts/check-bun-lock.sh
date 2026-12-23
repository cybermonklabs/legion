#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

committed=$(mktemp)
trap 'rm -f "$committed"' EXIT
cp bun.lock "$committed"

status=0
bun install --lockfile-only --ignore-scripts || status=$?
if [ "$status" != 0 ]; then
  echo "::error file=bun.lock::bun install --lockfile-only failed (exit $status; its output is above). Its Bazel target has no registry, so there a dependency a workspace manifest names and bun.lock does not hold fails this way: run bun install and commit bun.lock"
  exit "$status"
fi
if ! diff -u --label 'bun.lock (committed)' --label 'bun.lock (bun install --lockfile-only)' "$committed" bun.lock; then
  echo "::error file=bun.lock::bun.lock disagrees with the workspace manifests; run bun install and commit bun.lock, and after a forward merge of main take one side's bun.lock whole before installing"
  exit 1
fi
echo "bun.lock agrees with the workspace manifests"
