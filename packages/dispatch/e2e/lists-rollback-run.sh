#!/usr/bin/env bash
# The browser target //packages/dispatch:e2e_lists_rollback_previous: lists-rollback.multiprocess,
# the rows that hold this build's page beside a process of the previous release. Dispatch B runs the
# release the target declares (//packages/envoy/scripts:dispatch_previous_release) and serves this
# build's dist, so no row runs that release's page: e2e/harness-processes.ts's webDistOf("b") reads
# the `web/` beside binary B, and the rows' first step refuses a B whose dist's real path is not
# A's (e2e/lists-rollback.multiprocess.e2e.ts).
#
#   e2e/lists-rollback-run.sh [playwright arguments]
#
# Each argument reaches Playwright after the file.
set -euo pipefail

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
: "${TEST_TMPDIR:?Bazel must supply a scratch directory}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
previous="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
commit=$(<"$previous/COMMIT")
if [[ "$commit" != "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?the target must name its earlier commit}" ]]; then
  echo "lists-rollback-run: Dispatch B is $commit, expected $DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE" >&2
  exit 1
fi

dist=$(realpath "${DISPATCH_E2E_WEB_DIST:?dispatch-browser-built-inputs.sh names the dist of this build}")
[[ -f "$dist/index.html" ]] || {
  echo "lists-rollback-run: $dist holds no index.html" >&2
  exit 2
}

build_b=$TEST_TMPDIR/lists-rollback-build-b
mkdir -p "$build_b"
cp "$previous/envoy-dispatch" "$build_b/envoy-dispatch"
ln -sfn "$dist" "$build_b/web"
export DISPATCH_PREVIOUS_BUILD="$previous"
export DISPATCH_E2E_PG_BIN="$PGBIN"
export DISPATCH_E2E_BINARY_B="$build_b/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$build_b/web"
exec bun run e2e:multiprocess:run -- \
  --project=chromium --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" \
  e2e/lists-rollback.multiprocess.e2e.ts "$@"
