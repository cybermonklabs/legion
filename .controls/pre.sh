#!/usr/bin/env bash
# Builds the frozen base (main f70e6663) binary and web bundle at /work/base-dispatch, which the
# two-process old-client rows read as build B. Copy this file into a plan dir as pre.sh.
set -u
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
  git fetch --unshallow --filter=blob:none --no-tags origin || exit 3
fi
git fetch --filter=blob:none --no-tags origin tag legion-envoy-v30.11.0 || exit 3
bun install --frozen-lockfile --ignore-scripts >/dev/null || exit 3
packages/envoy/scripts/build-dispatch-build.sh --commit f70e66631bc1efff00456172687cc96aa2fc97c4 --out /work/base-dispatch || exit 3
