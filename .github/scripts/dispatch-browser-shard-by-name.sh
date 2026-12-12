#!/usr/bin/env bash
# Run one native browser target by name, without affected-target selection.
# From the repository root: dispatch-browser-shard-by-name.sh <job> <shard> <lane>
# SERVICE_IMAGES_JSON and SERVICE_SETTINGS_JSON come from the step "Declare the browser runtime
# inputs" (runtime-inputs browser <lane>). runtime-inputs services, which setup-bazel built into
# $RUNNER_TEMP/legion-runtime-inputs, writes LEGION_SERVICE_IMAGES/SETTINGS from them, as the
# configured browser step does; setup-bazel supplies runner tools.
set -euo pipefail

job=$1
shard=$2
lane=$3
runtime_inputs=$("$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs" services \
  --images-json "$SERVICE_IMAGES_JSON" --settings-json "$SERVICE_SETTINGS_JSON")
while IFS='=' read -r name value; do export "$name=$value"; done <<<"$runtime_inputs"
out="$RUNNER_TEMP/bazel-test/$job-shard-$shard"
mkdir -p "$out"
legacy_flags=()
[ "$lane" != full ] || legacy_flags+=(--test_env=DISPATCH_E2E_LEGACY_WEB_DIST)
bazel test --config=ci --run_under=//bazel/tools:with_tools \
  "${legacy_flags[@]}" --test_env=DISPATCH_E2E_PG_CONNECTIONS \
  --test_env=GITHUB_WORKSPACE --test_env=RUNNER_TEMP --test_env=PLAYWRIGHT_BROWSERS_PATH \
  --test_env=LC_ALL --test_env=LANG --nozip_undeclared_test_outputs \
  --remote_download_outputs=all --build_event_json_file="$out/bep.json" \
  "//packages/dispatch:e2e_${lane//-/_}_shard_${shard}"
