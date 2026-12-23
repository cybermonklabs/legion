#!/usr/bin/env bash
set -euo pipefail

if [[ -z "${DISPATCH_E2E_PG_IMAGE:-}" && -z "${DISPATCH_E2E_PG_BIN:-}" && -n "${PGBIN:-}" ]]; then
  export DISPATCH_E2E_PG_BIN=$PGBIN
fi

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
exec bun run e2e:multiprocess:run -- --output "e2e/test-results/$target" cross-build.multiprocess
