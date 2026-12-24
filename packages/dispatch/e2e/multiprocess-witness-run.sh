#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo 'usage: multiprocess-witness-run.sh <revision|store-gate>' >&2
  exit 2
}

[[ $# == 1 ]] || usage
case "$1" in
  revision) row='witness build:declared-revision$' ;;
  store-gate) row='witness control:store-gate$' ;;
  *) usage ;;
esac

# Read the Bazel action inputs before the timing wrapper loads per-run CI metadata.
source_commit=${DISPATCH_E2E_WITNESS_SOURCE_COMMIT-${GITHUB_SHA:-}}
if [[ ! $source_commit =~ ^[0-9a-f]{40}$ ]]; then
  echo 'multiprocess-witness-run: set DISPATCH_E2E_WITNESS_SOURCE_COMMIT to the built source commit (40 lowercase hex digits)' >&2
  exit 2
fi
export DISPATCH_E2E_WITNESS_SOURCE_COMMIT=$source_commit

: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
export DISPATCH_E2E_PG_BIN=$PGBIN
export DISPATCH_E2E_TWO_PROCESS_WITNESS=1
exec ../../.github/scripts/dispatch-browser-run-identity.sh \
  bun run e2e:multiprocess:run -- --project=chromium --grep "$row" \
  --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" e2e/concurrent-witness.multiprocess.e2e.ts
