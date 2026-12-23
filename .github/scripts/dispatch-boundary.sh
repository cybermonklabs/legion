#!/usr/bin/env bash
# Check Dispatch's module dependency order. Bazel's per-package Go analysis checks
# imports of Envoy internals and use of raw bus handles separately.
#
# Run from the checkout, with the comparison base:
#   DISPATCH_MODULES_BASE=<commit> .github/scripts/dispatch-boundary.sh
set -euo pipefail

cd "$(dirname "$0")/../../packages/envoy"

quality_cache=$(mktemp -d)
trap 'rm -rf "$quality_cache"' EXIT
golangci="$quality_cache/golangci-lint"
go run ./cmd/dispatch-modules build-golangci-lint "$golangci"
mode=$(../../.github/scripts/dispatch-modules-mode.sh)
case $mode in
  'check --exact') exact=--exact ;;
  check) exact= ;;
  *) echo "::error file=.github/scripts/dispatch-modules-mode.sh::it printed '$mode', and the check takes check or check --exact"; exit 1 ;;
esac
status=0
# shellcheck disable=SC2086 # exact is --exact or nothing, split on purpose
go run ./cmd/dispatch-modules lint $exact --golangci-lint "$golangci" || status=1
go run ./cmd/dispatch-modules prove --golangci-lint "$golangci" || status=1
exit "$status"
