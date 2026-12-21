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
# else the build), so no other test has to run first and no two targets share a directory. On such
# a leg, where DISPATCH_BUILD_CACHE is set, the leg built the previous release for its readers, so
# the target resolves the commit the leg built (DISPATCH_LEG_PREVIOUS_COMMIT, as
# TWO_BUILDS_PREVIOUS), holds itself to that copy (e2e/previous-build-check.sh) and fails by name
# where the leg left none, rather than let prepare build one.
#
# The run writes its Playwright output under e2e/test-results/<target> (--output, which Playwright
# resolves from this package): a run empties its output directory when it starts, so a shared one
# would lose the other target's artifacts.
#
# Its Chromium preloads e2e/chromium-netlink.c, as every Chromium of the browser suite does
# (e2e/chromium-network.ts), so an address another container adds to the machine fails none of its
# pages' requests.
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
  if [[ "$build" == previous && -n "${DISPATCH_BUILD_CACHE:-}" ]]; then
    [[ -z "${DISPATCH_LEG_PREVIOUS_COMMIT:-}" ]] || export TWO_BUILDS_PREVIOUS=$DISPATCH_LEG_PREVIOUS_COMMIT
    e2e/previous-build-check.sh
  fi
  "$prepare" prepare "$build" "$dir"
fi
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
exec bun run e2e:multiprocess:run -- --output "e2e/test-results/$target" cross-build.multiprocess
