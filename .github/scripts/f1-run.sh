#!/usr/bin/env bash
# Scratch only (INFRA-8855 row F1), never on a pull request: runs targets the way the pull request
# that reads a job's -trimpath build cache runs them. The Bazel invocation is the one bazel-shards
# builds for the named configuration (tools/bazelci/cmd/bazel-shards/run.go, groupCommand), with
# that configuration's flags from .github/ci/configurations.json, plus
# --run_under=//bazel/tools:with_tools (each target sets LEGION_GO_BUILD_CACHE=job, so the wrapper
# adds -trimpath -count=1), --test_env=GOFLAGS=-x so each test log names each compile and vet, and
# --nocache_test_results. GOCACHE is the caller's. Prints one line per target: the leg, the key the
# leg restored, the target, its test attempt's seconds and status, and its compile and vet counts.
#
# Usage: f1-run.sh <leg> <restored key or empty> <configuration> <target>...
set -euo pipefail
leg=$1 key=${2:-} configuration=$3
shift 3
out="$RUNNER_TEMP/f1-out/$leg"
mkdir -p "$out" "${GOCACHE:?f1-run.sh needs GOCACHE}"
echo "F1 leg $leg: restored key '${key:-none}', GOCACHE $GOCACHE holds $(find "$GOCACHE" -type f | wc -l) files"
.github/scripts/go-cache-working-set.sh begin "$RUNNER_TEMP/f1-working-set-$leg"
workflow=$(jq -er --arg c "$configuration" '.configurations[] | select(.name == $c) | .executor.workflow' .github/ci/configurations.json)
LEGION_TEST_RUNTIME_ID=$(sha256sum -- "$workflow" .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
export LEGION_TEST_RUNTIME_ID=${LEGION_TEST_RUNTIME_ID%% *}
printf '%s\n' "$@" > "$out/targets.txt"
mapfile -t flags < <(jq -er --arg c "$configuration" '.configurations[] | select(.name == $c) | .flags[]' .github/ci/configurations.json)
status=0
bazel test --config=ci "${flags[@]}" --run_under=//bazel/tools:with_tools --test_env=GOFLAGS=-x \
  --nocache_test_results --nozip_undeclared_test_outputs \
  --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion \
  --target_pattern_file="$out/targets.txt" || status=$?
.github/scripts/go-cache-working-set.sh end "$RUNNER_TEMP/f1-working-set-$leg" || true
echo "F1 leg $leg: bazel exit $status"
jq -c 'select(.id.testResult) | {label: .id.testResult.label, status: .testResult.status, seconds: .testResult.testAttemptDuration,
       log: ([.testResult.testActionOutput[]? | select(.name == "test.log") | .uri][0] // "")}' "$out/bep.json" |
  while IFS= read -r row; do
    label=$(jq -r .label <<<"$row")
    log=$(jq -r .log <<<"$row")
    log=${log#file://}
    name=${label##*:}
    cp -- "$log" "$out/$name.test.log" 2>/dev/null || : > "$out/$name.test.log"
    compiles=$(grep -c 'pkg/tool/[^/ ]*/compile ' "$out/$name.test.log" || true)
    vets=$(grep -c 'pkg/tool/[^/ ]*/vet ' "$out/$name.test.log" || true)
    printf 'F1 leg=%s key=%s target=%s status=%s seconds=%s compiles=%s vets=%s\n' \
      "$leg" "${key:-none}" "$label" "$(jq -r .status <<<"$row")" "$(jq -r .seconds <<<"$row")" "$compiles" "$vets" |
      tee -a "$GITHUB_STEP_SUMMARY" "$out/summary.txt"
  done
exit "$status"
