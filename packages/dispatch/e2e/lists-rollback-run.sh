#!/usr/bin/env bash
# The browser target //packages/dispatch:e2e_lists_rollback_previous: lists-rollback.multiprocess,
# the row that takes this build's page through a rollback to the previous release and the roll
# forward after it, with Dispatch B running the previous release's envoy-dispatch and serving this
# build's dist, so no row runs that release's page.
#
#   e2e/lists-rollback-run.sh [playwright arguments]
#
# Each argument reaches Playwright after the file.
#
# The previous release is the directory DISPATCH_PREVIOUS_BUILD names where the caller built it
# (packages/envoy/scripts/build-dispatch-build.sh), else a build this script prepares under
# TEST_TMPDIR, or a directory of its own outside Bazel, with
# packages/envoy/scripts/dispatch-build-prepare.sh, as e2e/cross-build-run.sh prepares it. Build B
# is a directory of that build's envoy-dispatch and a `web` link, by absolute path, to Dispatch A's
# dist: DISPATCH_E2E_WEB_DIST, a path from packages/envoy, where a Bazel target names the dist it
# built, and this package's web/dist otherwise. e2e/harness-processes.ts's webDistOf("b") reads the
# `web/` beside binary B, so it names the dist B serves, and the row's first step refuses a B whose
# dist's real path is not A's (e2e/lists-rollback.multiprocess.e2e.ts).
#
# The run writes its Playwright output under e2e/test-results/<target> (--output): a run empties
# its output directory when it starts, so a shared one would lose another target's artifacts.
#
# Run from packages/dispatch, as the target runs it (bazel/sh/checkout.sh --in packages/dispatch).
set -euo pipefail

target=e2e_lists_rollback_previous
scratch=${TEST_TMPDIR:-$(mktemp -d)}

previous=${DISPATCH_PREVIOUS_BUILD:-}
if [[ -z "$previous" ]]; then
  previous=$scratch/dispatch-previous
  ../envoy/scripts/dispatch-build-prepare.sh prepare previous "$previous"
fi

if [[ -n "${DISPATCH_E2E_WEB_DIST:-}" ]]; then
  dist=$(cd ../envoy && realpath "$DISPATCH_E2E_WEB_DIST")
else
  dist=$(realpath web/dist)
fi
[[ -f "$dist/index.html" ]] || {
  echo "e2e/lists-rollback-run.sh: $dist holds no index.html; build this build's web first (bun run build:web:test)" >&2
  exit 2
}

build_b=$scratch/lists-rollback-build-b
mkdir -p "$build_b"
cp "$previous/envoy-dispatch" "$build_b/envoy-dispatch"
ln -sfn "$dist" "$build_b/web"
export DISPATCH_E2E_BINARY_B="$build_b/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$build_b/web"
exec bun run e2e:multiprocess:run -- --output "e2e/test-results/$target" \
  lists-rollback.multiprocess "$@"
