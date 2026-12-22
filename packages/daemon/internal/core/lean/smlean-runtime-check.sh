#!/usr/bin/env bash
set -euo pipefail

root=packages/daemon/internal/core/lean/.lake/build/lib/lean/Cores/Workflow
compiled() { [[ -s "$root/$1.olean" ]]; }
if compiled SMLeanMissingControl; then
  printf 'missing-module control unexpectedly passed\n' >&2
  exit 1
fi
for module in Faults/AcceptanceReport Faults/FirstStartRejoin ProofsBase ProofsReturn PullRequestRules \
    Rows/Inputs Rows/ReturnWhole; do
  if ! compiled "$module"; then
    printf 'missing proof module output: %s\n' "$module" >&2
    exit 1
  fi
  printf 'compiled Cores.Workflow.%s\n' "$module"
done
