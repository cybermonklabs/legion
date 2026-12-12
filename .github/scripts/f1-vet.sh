#!/usr/bin/env bash
# Scratch only (INFRA-8855 row F1), never on a pull request: envoy-go-build's darwin vet the way
# the pull request that declares it runs it. The Bazel invocation is the one bazel-shards builds for
# the envoy-go-build-vet-darwin configuration (tools/bazelci/cmd/bazel-shards/run.go,
# groupCommand), with that configuration's flags from .github/ci/configurations.json, plus
# --run_under=//bazel/tools:with_tools (the target sets LEGION_GO_BUILD_CACHE=job, so the wrapper
# adds -trimpath -count=1), --test_env=GOFLAGS=-x so the log names each compile and vet, and
# --nocache_test_results. GOCACHE is the caller's. Prints one line: the leg, the key it restored,
# Bazel's exit status, the test attempt's seconds and the compile and vet counts.
#
# Usage: f1-vet.sh <leg> <restored key or empty>
set -euo pipefail
leg=$1
key=${2:-}
out="$RUNNER_TEMP/f1-out/$leg"
mkdir -p "$out" "${GOCACHE:?f1-vet.sh needs GOCACHE}"
echo "F1 leg $leg: restored key '${key:-none}', GOCACHE $GOCACHE holds $(find "$GOCACHE" -type f | wc -l) files"
.github/scripts/go-cache-working-set.sh begin "$RUNNER_TEMP/f1-working-set-$leg"
LEGION_TEST_RUNTIME_ID=$(sha256sum -- .github/workflows/ci-job-envoy-go-build.yaml .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
export LEGION_TEST_RUNTIME_ID=${LEGION_TEST_RUNTIME_ID%% *}
printf '//packages/envoy:go_vet_darwin\n' > "$out/targets.txt"
mapfile -t flags < <(jq -er '.configurations[] | select(.name == "envoy-go-build-vet-darwin") | .flags[]' .github/ci/configurations.json)
status=0
bazel test --config=ci "${flags[@]}" --run_under=//bazel/tools:with_tools --test_env=GOFLAGS=-x \
  --nocache_test_results --nozip_undeclared_test_outputs \
  --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion \
  --target_pattern_file="$out/targets.txt" || status=$?
.github/scripts/go-cache-working-set.sh end "$RUNNER_TEMP/f1-working-set-$leg" || true
log=$(jq -r 'select(.id.testResult) | .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$out/bep.json" | head -n 1)
cp -- "${log#file://}" "$out/test.log" || : > "$out/test.log"
seconds=$(jq -r 'select(.id.testResult) | .testResult.testAttemptDuration // empty' "$out/bep.json" | head -n 1)
compiles=$(grep -c 'pkg/tool/[^/ ]*/compile ' "$out/test.log" || true)
vets=$(grep -c 'pkg/tool/[^/ ]*/vet ' "$out/test.log" || true)
printf 'F1 leg=%s key=%s exit=%s passed_in=%s compiles=%s vets=%s\n' \
  "$leg" "${key:-none}" "$status" "${seconds:-unknown}" "$compiles" "$vets" | tee -a "$GITHUB_STEP_SUMMARY" "$out/summary.txt"
exit "$status"
