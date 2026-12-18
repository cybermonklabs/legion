#!/usr/bin/env bash
# Run one leg of the nightly's browser shard job by name, without affected-target selection: the
# group targets of the test suite //packages/dispatch:e2e_full_leg_<leg>. The nightly runs the full
# lane only, so `full` is the one lane it takes.
#
# From the repository root: dispatch-browser-shard-by-name.sh <job> <leg> full
#
# Before Bazel runs, it writes the suite's test labels, one a line, to targets.txt in
# $RUNNER_TEMP/bazel-test/<job>-shard-<leg>/, beside the BEP file bep.json, and then tests exactly
# those labels. dispatch-browser-shard-outputs.sh reads both files and owes every label's outputs,
# so a target Bazel left no result for is still named. A suite whose query names no test fails
# here by name: an empty set runs nothing, which is no pass.
#
# LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS are already in the environment: the step
# "Declare the browser runtime inputs" wrote them to GITHUB_ENV, and bazel/rc/ci-test-env.bazelrc
# forwards them.
# --nobuild_event_json_file_path_conversion keeps each output's file:// URI in the BEP file, which
# dispatch-browser-shard-outputs.sh reads; with a remote cache Bazel would write bytestream:// URIs.
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "::error::dispatch-browser-shard-by-name.sh takes <job> <leg> full" >&2
  exit 1
fi
job=$1
leg=$2
lane=$3
[[ $leg =~ ^[1-9][0-9]*$ ]] || { echo "::error::invalid browser leg: $leg" >&2; exit 1; }
[ "$lane" = full ] || { echo "::error::invalid browser lane: $lane (the nightly's legs run the full lane only)" >&2; exit 1; }
suite="//packages/dispatch:e2e_full_leg_${leg}"
out="$RUNNER_TEMP/bazel-test/$job-shard-$leg"
mkdir -p "$out"
bazel query "tests($suite)" --output=label > "$out/targets.txt"
mapfile -t labels < "$out/targets.txt"
if [ "${#labels[@]}" -eq 0 ]; then
  echo "::error::tests($suite) names no test target, so leg $leg of the $lane lane would run nothing" >&2
  exit 1
fi
# LC_ALL and LANG pass the image's C.UTF-8 through, which Bazel's test environment drops: under
# the C locale Chromium cannot make a file name of a download named outside ASCII, and saves it
# as `download`.
bazel test --config=ci \
  --test_env=GITHUB_WORKSPACE --test_env=RUNNER_TEMP --test_env=PLAYWRIGHT_BROWSERS_PATH \
  --test_env=LC_ALL --test_env=LANG --nozip_undeclared_test_outputs \
  --build_event_json_file="$out/bep.json" \
  --nobuild_event_json_file_path_conversion \
  "${labels[@]}"
