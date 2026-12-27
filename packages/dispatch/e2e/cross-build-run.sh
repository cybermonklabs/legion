#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 1 || $# -gt 3 || -z "$1" ||
      ( $# -ge 2 && "$2" != --list && "$2" != --list-all ) ||
      ( $# == 3 && "$3" != --reporter=json ) ]]; then
  echo 'usage: cross-build-run.sh <title-regex> [<--list|--list-all> [--reporter=json]]' >&2
  exit 2
fi
pattern=$1
shift
if [[ "${1:-}" == --list-all ]]; then
  pattern='.*'
  shift
  set -- --list "$@"
fi
if [[ "${2:-}" == --reporter=json ]]; then
  export PLAYWRIGHT_JSON_OUTPUT_FILE="${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}/playwright-list.json"
fi

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
dir="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
commit=$(<"$dir/COMMIT")
if [[ "$commit" != "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?the target must name its earlier commit}" ]]; then
  echo "cross-build-run: Dispatch B is $commit, expected $DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE" >&2
  exit 1
fi
export DISPATCH_PREVIOUS_BUILD="$dir"
export DISPATCH_E2E_PG_BIN="$PGBIN"
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
exec bun run e2e:multiprocess:run -- \
  --project=chromium --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" \
  --grep "$pattern" "$@" e2e/cross-build.multiprocess.e2e.ts
