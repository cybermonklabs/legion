#!/usr/bin/env bash
# The browser cross-build target (//packages/dispatch:e2e_cross_build_previous):
# cross-build.multiprocess against the previous build's server and dashboard as Dispatch B.
#
#   e2e/cross-build-run.sh previous
#
# The previous build is the directory DISPATCH_PREVIOUS_BUILD names where the caller sets it, and
# passes it by --test_env. Where it is unset, as in ci.yaml's test-x86_64 legs, the target prepares
# the build itself into its own $TEST_TMPDIR with
# packages/envoy/scripts/dispatch-build-prepare.sh (a verified copy of a DISPATCH_BUILD_CACHE entry,
# else the build), so no other test has to run first and no two targets share a directory.
#
# The run writes its Playwright output under e2e/test-results/<target> (--output, which Playwright
# resolves from this package): a run empties its output directory when it starts, so a shared one
# would lose the other target's artifacts.
#
# e2e/own-network.sh runs it in a network namespace of its own, so an address another container
# adds to the machine reaches no page of its browser; the script's header says what that avoids.
#
# Run from packages/dispatch, as the targets run it (bazel/sh/checkout.sh --in packages/dispatch).
set -euo pipefail

case "${1:-}" in
previous) variable=DISPATCH_PREVIOUS_BUILD target=e2e_cross_build_previous ;;
*)
  echo "usage: e2e/cross-build-run.sh previous" >&2
  exit 2
  ;;
esac
build=$1
prepare=../envoy/scripts/dispatch-build-prepare.sh

dir=${!variable:-}
if [[ -z "$dir" ]]; then
  : "${TEST_TMPDIR:?e2e/cross-build-run.sh prepares its build under TEST_TMPDIR, which Bazel sets, unless $variable names one}"
  dir=$TEST_TMPDIR/dispatch-$build
  "$prepare" prepare "$build" "$dir"
fi
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
exec e2e/own-network.sh bun run e2e:multiprocess:run -- --output "e2e/test-results/$target" cross-build.multiprocess
