#!/usr/bin/env bash
# Run the generator's planted-import proof when its inputs changed. An unknown base runs it.
set -euo pipefail
base=${1:-}
if [[ -z $base ]] || ! git merge-base --is-ancestor "$base" HEAD 2>/dev/null; then
  echo prove
  exit
fi
if git diff --quiet "$base" HEAD -- \
  .dispatch/architecture \
  packages/envoy/cmd/dispatch-modules \
  packages/envoy/internal/dispatch/architecture/notes \
  packages/envoy/programfile \
  packages/envoy/internal/dispatch/tables \
  packages/envoy/.golangci-boundaries.yml \
  packages/envoy/go.mod packages/envoy/go.sum go.work go.work.sum \
  .github/ci-tools.yaml tools/quality/internal/tools/golangci.go \
  .github/scripts/dispatch-modules-prove.sh; then
  echo skip
else
  # A difference or an unreadable diff both run the proof.
  echo prove
fi
