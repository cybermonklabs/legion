#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "::error::dispatch-browser-shard-by-name.sh takes <job> <leg>" >&2
  exit 1
fi
job=$1
leg=$2
[[ $leg =~ ^[1-9][0-9]*$ ]] || { echo "::error::invalid browser leg: $leg" >&2; exit 1; }
suite="//packages/dispatch:e2e_full_leg_${leg}"
out="$RUNNER_TEMP/bazel-test/$job-shard-$leg"
mkdir -p "$out"
bazel query "tests($suite)" --output=label > "$out/targets.txt"
mapfile -t labels < "$out/targets.txt"
if [ "${#labels[@]}" -eq 0 ]; then
  echo "::error::tests($suite) names no test target, so leg $leg of the full lane would run nothing" >&2
  exit 1
fi
bazel test --config=ci \
  --test_env=GITHUB_WORKSPACE --test_env=RUNNER_TEMP --test_env=PLAYWRIGHT_BROWSERS_PATH \
  --test_env=LC_ALL --test_env=LANG --nozip_undeclared_test_outputs \
  --build_event_json_file="$out/bep.json" \
  --nobuild_event_json_file_path_conversion \
  "${labels[@]}"
