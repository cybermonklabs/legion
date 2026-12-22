#!/usr/bin/env bash
# The command of //packages/envoy-client:bun_test_release_one_stack: release-one-stack.live.test.ts
# beside the base build release 1 serves with.
#
#   scripts/release-one-stack-run.sh [bun test argument]...
#
# The base is the directory DISPATCH_RELEASE_ONE_BASE_BUILD names where the caller built it
# (packages/envoy/scripts/build-dispatch-build.sh), and it is refused before Bun starts unless its
# COMMIT is RELEASE_ONE_BASE_COMMIT of packages/envoy/scripts/dispatch-build-pins.txt, the rule the
# two-build rows hold their base to (openPinnedBuild), which this script cannot import. Where it is
# unset, the target prepares the base itself into its own $TEST_TMPDIR with
# packages/envoy/scripts/dispatch-build-prepare.sh. Either way DISPATCH_BASE_BINARY names its
# server for the test.
#
# RELEASE_ONE_WEB_DIST, the runfile path of //packages/dispatch:web_dist the target sets, becomes
# DISPATCH_RELEASE_ONE_WEB_DIST, the web build the stacks serve, so no Vite build runs in the
# checkout. The contracts are built before Bun, as the browser targets build them: the browser
# step's Playwright child loads @legion/contracts' dist/ under Node. Every argument is passed on to
# `bun test`, so `--test_arg -t --test_arg <name>` runs one row.
#
# Run from packages/envoy-client, as the target runs it (bazel/sh/checkout.sh).
set -euo pipefail

pins=../envoy/scripts/dispatch-build-pins.txt
prepare=../envoy/scripts/dispatch-build-prepare.sh

pin=$(sed -n 's/^RELEASE_ONE_BASE_COMMIT=//p' "$pins")
if [[ ! "$pin" =~ ^[0-9a-f]{40}$ ]]; then
  echo "release-one-stack-run.sh: $pins sets RELEASE_ONE_BASE_COMMIT to '$pin', not a full commit sha" >&2
  exit 1
fi

dir=${DISPATCH_RELEASE_ONE_BASE_BUILD:-}
if [[ -n "$dir" ]]; then
  commit=$(cat "$dir/COMMIT" 2>/dev/null || true)
  if [[ "$commit" != "$pin" ]]; then
    echo "release-one-stack-run.sh: DISPATCH_RELEASE_ONE_BASE_BUILD names $dir, a build of '${commit:-no COMMIT}', not RELEASE_ONE_BASE_COMMIT $pin" >&2
    exit 1
  fi
else
  : "${TEST_TMPDIR:?release-one-stack-run.sh prepares the base under TEST_TMPDIR, which Bazel sets, unless DISPATCH_RELEASE_ONE_BASE_BUILD names one}"
  dir=$TEST_TMPDIR/dispatch-release-one-base
  "$prepare" prepare release-one-base "$dir"
fi
if [[ ! -x "$dir/envoy-dispatch" ]]; then
  echo "release-one-stack-run.sh: the base build $dir holds no executable envoy-dispatch" >&2
  exit 1
fi
export DISPATCH_BASE_BINARY="$dir/envoy-dispatch"

if [[ -n "${RELEASE_ONE_WEB_DIST:-}" ]]; then
  export DISPATCH_RELEASE_ONE_WEB_DIST="${TEST_SRCDIR:?RELEASE_ONE_WEB_DIST is a runfile path, read under TEST_SRCDIR}/$RELEASE_ONE_WEB_DIST"
fi

bun ../contracts/scripts/gen-api.ts
(cd ../dispatch && bun run build:contracts)
exec bun test --preload @legion/test-fixtures/row-deadline --timeout 300000 \
  src/__tests__/release-one-stack.live.test.ts "$@"
