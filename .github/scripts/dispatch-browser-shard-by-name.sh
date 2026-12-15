#!/usr/bin/env bash
# Run one native browser target by name, without affected-target selection.
# From the repository root: dispatch-browser-shard-by-name.sh <job> <shard> <lane>
# LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS are already in the environment: the step
# "Declare the browser runtime inputs" wrote them to GITHUB_ENV, and .bazelrc forwards them.
# --nobuild_event_json_file_path_conversion keeps each output's file:// URI in the BEP file, which
# dispatch-browser-shard-outputs.sh reads; with a remote cache Bazel would write bytestream:// URIs.
set -euo pipefail

job=$1
shard=$2
lane=$3
out="$RUNNER_TEMP/bazel-test/$job-shard-$shard"
mkdir -p "$out"
bazel query "tests(//packages/dispatch:e2e_${lane//-/_}_shard_${shard})" --output=label > "$out/targets.txt"
lane_flags=()
[ "$lane" != pull-request ] || lane_flags+=(--define=dispatch_browser_lane=pull-request)
bazel test --config=ci "${lane_flags[@]}" \
  --test_env=GITHUB_WORKSPACE --test_env=RUNNER_TEMP --test_env=PLAYWRIGHT_BROWSERS_PATH \
  --test_env=LC_ALL --test_env=LANG --nozip_undeclared_test_outputs \
  --build_event_json_file="$out/bep.json" \
  --nobuild_event_json_file_path_conversion \
  "//packages/dispatch:e2e_${lane//-/_}_shard_${shard}"
