#!/usr/bin/env bash
# One target of the browser cross-build pair (//packages/dispatch:e2e_cross_build_previous and
# :e2e_cross_build_first_rollout): cross-build.multiprocess against an earlier build's server and
# dashboard as Dispatch B.
#
#   e2e/cross-build-run.sh <previous|first-rollout>
#
# The earlier build is the directory DISPATCH_PREVIOUS_BUILD or DISPATCH_FIRST_ROLLOUT_BUILD names
# where the caller sets it (ci-job-dispatch-two-builds.yaml's steps build both under $RUNNER_TEMP
# before this target and pass them, with FIRST_ROLLOUT_COMMIT, by --test_env). Where it is unset,
# the target prepares the build itself into its own $TEST_TMPDIR with
# packages/envoy/scripts/dispatch-build-prepare.sh (a verified copy of a DISPATCH_BUILD_CACHE entry,
# else the build), and reads the first-rollout commit from that script's pin, so no other test has
# to run first and no two targets share a directory.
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
first-rollout) variable=DISPATCH_FIRST_ROLLOUT_BUILD target=e2e_cross_build_first_rollout ;;
*)
  echo "usage: e2e/cross-build-run.sh <previous|first-rollout>" >&2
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
if [[ "$build" == first-rollout ]]; then
  # The run holds Dispatch B to this commit and to a fleet whose lowest schema version is 0
  # (e2e/first-rollout.ts).
  commit=${FIRST_ROLLOUT_COMMIT:-}
  [[ -n "$commit" ]] || commit=$("$prepare" resolve first-rollout)
  export DISPATCH_E2E_FIRST_ROLLOUT_COMMIT="$commit"
fi
exec e2e/own-network.sh bun run e2e:multiprocess:run -- --output "e2e/test-results/$target" cross-build.multiprocess
