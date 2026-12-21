#!/usr/bin/env bash
# One target of the browser cross-build pair (//packages/dispatch:e2e_cross_build_previous and
# :e2e_cross_build_first_rollout): cross-build.multiprocess against an earlier build's server and
# dashboard as Dispatch B.
#
#   e2e/cross-build-run.sh <previous|first_rollout>
#
# The test declares the earlier release's directory and names its runfiles path in
# BUN_RUNNER_RUNFILE_ONLY_EARLIER_BUILD. It supplies its expected first-rollout commit from the
# pin; a previous comparison in CI checks its build against the commit the leg resolved.
#
# Its Chromium preloads e2e/chromium-netlink.c, as every Chromium of the browser suite does
# (e2e/chromium-network.ts), so an address another container adds to the machine fails none of its
# pages' requests.
#
# Run from packages/dispatch (bazel/bun/runner.sh), after the built-inputs wrapper.
set -euo pipefail

case "${1:-}" in
previous) variable=DISPATCH_PREVIOUS_BUILD expected=${DISPATCH_NEWEST_RELEASE_COMMIT:-} ;;
first_rollout)
  variable=DISPATCH_FIRST_ROLLOUT_BUILD
  expected=${DISPATCH_E2E_FIRST_ROLLOUT_COMMIT:?the target must declare the first-rollout commit}
  ;;
*)
  echo "usage: e2e/cross-build-run.sh <previous|first_rollout>" >&2
  exit 2
  ;;
esac

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_EARLIER_BUILD:?the target must declare an earlier Dispatch build}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
dir=$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_EARLIER_BUILD
commit=$(<"$dir/COMMIT")
if [[ -n "$expected" && "$commit" != "$expected" ]]; then
  echo "cross-build-run: Dispatch B is $commit, expected $expected" >&2
  exit 1
fi
export "$variable=$dir"
export DISPATCH_E2E_PG_BIN=$PGBIN
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
output=${TEST_UNDECLARED_OUTPUTS_DIR:+$TEST_UNDECLARED_OUTPUTS_DIR/test-results}
exec bun run e2e:multiprocess:run -- --output "${output:-e2e/test-results/e2e_cross_build_$1}" cross-build.multiprocess
