#!/usr/bin/env bash

nats_source_prepare() {
  local scratch=$1 evidence=$2
  nats_source_context=.
  nats_source_images=()
  if [ -n "${NATS_IMAGE_SOURCE_JSON:-}" ]; then
    nats_source_context="$scratch/context"
    python3 .github/scripts/nats-image-source.py stage \
      --candidate-json "$NATS_IMAGE_SOURCE_JSON" --source "$PWD" \
      --dest "$nats_source_context" --out "$evidence/stage"
  fi
}

nats_source_inspect() {
  local surface=$1 image=$2 evidence=$3
  local -a binaries=() requirements=()
  case "$surface" in
    intake-receiver | intake-processor)
      binaries=("/usr/local/bin/envoy-$surface")
      requirements=(--require-sdk "${binaries[0]}")
      ;;
    envoy | held-port)
      binaries=(
        /usr/local/bin/envoy-listener /usr/local/bin/envoy-probe
        /usr/local/bin/envoy-dispatch /usr/local/bin/envoy-broker
        /usr/local/bin/agent-secrets
      )
      requirements=(
        --require-sdk /usr/local/bin/envoy-probe
        --require-sdk /usr/local/bin/envoy-dispatch
        --require-sdk /usr/local/bin/envoy-broker
        --no-sdk /usr/local/bin/agent-secrets
      )
      if [ "$surface" = held-port ]; then
        binaries+=(/usr/local/libexec/envoy-listener)
        requirements+=(--no-sdk /usr/local/bin/envoy-listener --require-sdk /usr/local/libexec/envoy-listener)
      else
        requirements+=(--require-sdk /usr/local/bin/envoy-listener)
      fi
      ;;
    compose)
      binaries=(/usr/local/bin/envoy-infra)
      requirements=(--require-sdk "${binaries[0]}")
      ;;
    merge-window)
      binaries=(/usr/local/bin/envoy-merge-window)
      requirements=(--no-sdk "${binaries[0]}")
      ;;
    *) printf 'unknown nonworker image surface: %s\n' "$surface" >&2; return 64 ;;
  esac
  local -a args=()
  local binary
  for binary in "${binaries[@]}"; do args+=(--binary "$binary"); done
  mkdir -p "$evidence"
  local status=0
  python3 .github/scripts/nats-image-source.py inspect \
    --candidate-json "$NATS_IMAGE_SOURCE_JSON" --image "$image" --out "$evidence" \
    "${args[@]}" "${requirements[@]}" > "$evidence/inspector.log" 2>&1 || status=$?
  printf '%s\n' "$status" > "$evidence/inspector.exit"
  cat "$evidence/inspector.log"
  return "$status"
}

nats_source_upstream_control() {
  local surface=$1 image=$2 dockerfile=$3 evidence=$4
  local upstream="$image-upstream" status=0
  nats_source_images+=("$upstream")
  mkdir -p "$evidence"
  docker buildx build --load --provenance=false --tag "$upstream" --file "$dockerfile" .
  nats_source_inspect "$surface" "$upstream" "$evidence" || status=$?
  # Only a completed image extraction and a source-selection refusal count as the control.
  test "$status" -eq 65
  jq -e --arg binary "/usr/local/bin/envoy-$surface" '
    .operation == "inspect" and .exit_code == 65 and
    .error.kind == "source-selection-refusal" and
    (.binaries | length == 1) and
    (.binaries[0] |
      .image_path == $binary and .nats.present == true and
      (.nats.dependencies | length == 1) and
      (.nats.dependencies[0] |
        .Path == "github.com/nats-io/nats.go" and .Version == "v1.55.0" and .Replace == null))
  ' "$evidence/report.json" > "$evidence/upstream-v1.55.0.json"
}
