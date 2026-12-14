#!/usr/bin/env bash
set -euo pipefail
usage='usage: nonworker-image-source-ci.sh {envoy|merge-window|intake-receiver|intake-processor} EVIDENCE_DIR'
if [ "$#" -ne 2 ] || [ -z "${NATS_IMAGE_SOURCE_JSON:-}" ]; then
  printf '%s\n' "$usage" >&2
  exit 64
fi
profile=$1
out=$2
case "$profile" in
  envoy | merge-window | intake-receiver | intake-processor) ;;
  *) printf '%s\n' "$usage" >&2; exit 64 ;;
esac
# Bazel includes its client's environment in the retained build events.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
LEGION_TEST_RUNTIME_ID=$(sha256sum -- "${WORKFLOW_FILE:?}" .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
export LEGION_TEST_RUNTIME_ID=${LEGION_TEST_RUNTIME_ID%% *}
scratch=$(mktemp -d "${RUNNER_TEMP:?}/nonworker-image-source-ci.XXXXXXXX")
images=()
cleanup() {
  local status=$? image
  for image in "${images[@]}"; do
    docker image rm "$image" >/dev/null || status=1
  done
  rm -rf "$scratch" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

run_target() {
  local unit=$1 target=$2 deadline=$3
  shift 3
  local evidence="$out/$unit" status=0 uri log dir relative
  mkdir -p "$evidence"
  printf '%s\n' "$target" > "$evidence/targets.txt"
  bazel test --config=ci --test_timeout="$deadline" \
    --test_env="NATS_IMAGE_SOURCE_JSON=$NATS_IMAGE_SOURCE_JSON" \
    --nozip_undeclared_test_outputs --nobuild_event_json_file_path_conversion \
    --build_event_json_file="$evidence/bep.json" \
    --execution_log_compact_file="$evidence/execution-log.binpb.zst" \
    "$@" "$target" || status=$?
  printf '%s\n' "$status" > "$evidence/bazel.exit"
  if [ -f "$evidence/bep.json" ]; then
    jq -c 'select(.id.testResult) | {id: .id.testResult, status: .testResult.status}' \
      "$evidence/bep.json" > "$evidence/test-results.jsonl"
    jq -r 'select(.id.testResult) | .testResult.testActionOutput[]? |
      select(.name == "test.log") | .uri' "$evidence/bep.json" > "$evidence/test-log-uris.txt"
    while IFS= read -r uri; do
      case "$uri" in
        file://*) log=${uri#file://} ;;
        *) printf 'nonlocal test log: %s\n' "$uri" >&2; return 1 ;;
      esac
      dir=$(dirname -- "$log")
      test -d "$dir"
      relative=${dir#*/testlogs/}
      mkdir -p "$evidence/testlogs/$relative"
      cp -RL -- "$dir/." "$evidence/testlogs/$relative/"
    done < "$evidence/test-log-uris.txt"
  fi
  return "$status"
}

case "$profile" in
  envoy)
    export ENVOY_SMOKE_IMAGE="${ENVOY_SMOKE_IMAGE:?}-${scratch##*/}"
    export ENVOY_SMOKE_HELD_PORT_IMAGE="${ENVOY_SMOKE_HELD_PORT_IMAGE:?}-${scratch##*/}"
    images+=("$ENVOY_SMOKE_IMAGE" "$ENVOY_SMOKE_HELD_PORT_IMAGE")
    run_target smoke-image //packages/envoy:smoke_image 1200 --test_env=ENVOY_SMOKE_IMAGE
    run_target heldport-image //packages/envoy/infra/host/heldportwrapper:heldport_image 900 \
      --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE
    ;;
  merge-window)
    export MERGE_WINDOW_IMAGE="${MERGE_WINDOW_IMAGE:?}-${scratch##*/}"
    images+=("$MERGE_WINDOW_IMAGE")
    run_target merge-window-image //packages/envoy:merge_window_image 900 --test_env=MERGE_WINDOW_IMAGE
    ;;
  intake-receiver)
    run_target receiver //packages/envoy:intake_receiver_image 900 --test_env=INTAKE_RECEIVER_IMAGE
    ;;
  intake-processor)
    run_target processor //packages/envoy:intake_processor_image 1200 --test_env=INTAKE_PROCESSOR_IMAGE
    ;;
esac
