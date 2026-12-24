#!/usr/bin/env bash
set -euo pipefail
source bazel/full-suite.sh
status=0
fail() { [ "$status" -ne 0 ] || status=1; }
full_suite --remote_download_toplevel "$@" || status=$?
out=/work/mainwatch
mkdir -p "$out/testlogs"
cp -RL bazel-testlogs/packages/dispatch/. "$out/testlogs/" || fail
"$RUNNER_TEMP/census-bin/bazel" build --config=ci --remote_download_toplevel //packages/dispatch:e2e_population || fail
cp -L bazel-bin/packages/dispatch/e2e_population.json "$out/" || fail
exit "$status"
