#!/usr/bin/env bash
# Merge real Playwright blob reports inside the production single-invocation bundles.
set -euo pipefail
scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$scripts/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export PLAYWRIGHT_CLI=${PLAYWRIGHT_CLI:-$root/packages/dispatch/node_modules/@playwright/test/cli.js}
if [ ! -f "$PLAYWRIGHT_CLI" ]; then
  echo '::error::the pinned Playwright CLI is required (PLAYWRIGHT_CLI or the workspace install)' >&2
  exit 1
fi
if [ -z "${BAZEL_CACHE:-}" ]; then
  GOFLAGS="${GOFLAGS:--p=1}" go -C "$root/tools" build -o "$work/bazel-cache" ./bazelci/cmd/bazel-cache
  export BAZEL_CACHE="$work/bazel-cache"
fi
REPORT_REPOSITORY="$root" GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v "$scripts/testdata/browser-report/report_test.go"
