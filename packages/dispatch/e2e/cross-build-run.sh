#!/usr/bin/env bash
set -euo pipefail
echo "PROBE wrapper-start $EPOCHREALTIME"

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
if [[ -n ${BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE:-} ]]; then
  export DISPATCH_E2E_PG_TEMPLATE="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PG_TEMPLATE"
fi
bun e2e/browser-run89-preflight.ts 2>&1 | while IFS= read -r line; do printf '%s %s\n' "$EPOCHREALTIME" "$line"; done
