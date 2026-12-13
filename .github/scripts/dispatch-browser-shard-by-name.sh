#!/usr/bin/env bash
# Prepared inputs and direct browser calls share the existing canonical runtime writer.
# Shards retain: <job> <shard> <lane>.
# Non-shards use: prepare <profile> <connections>, or run <job> <profile> <leg>.
set -euo pipefail

writer="$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs"
if [ "${1:-}" = prepare ]; then
  [ "$#" -eq 3 ] || { echo 'prepare requires <profile> <connections>' >&2; exit 2; }
  profile=$2
  export DISPATCH_E2E_PG_CONNECTIONS=$3
  flags=(--profile "$profile" --root "$PWD" --connections "$3" --discover-runtime)
  case "$profile" in
    chromium-alone | chromium-bus | firefox-alone | webkit-alone)
      export DISPATCH_E2E_SERVER_BIN="$GITHUB_WORKSPACE/packages/envoy/out/dispatch-e2e-broker/dispatch"
      export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
      unset DISPATCH_E2E_PG_IMAGE
      flags+=(--postgresql-bin "$DISPATCH_E2E_PG_BIN")
      printf 'DISPATCH_E2E_PG_BIN=%s\n' "$DISPATCH_E2E_PG_BIN" >> "$GITHUB_ENV"
      if [ "$profile" = chromium-bus ]; then
        bazel build --config=ci //packages/envoy/internal/testnats/cmd/natsd:natsd >&2
        natsd=$(bazel cquery --config=ci --output=files //packages/envoy/internal/testnats/cmd/natsd:natsd)
        execution_root=$(bazel info execution_root)
        flags+=(--natsd "$execution_root/$natsd")
      fi
      ;;
    multiprocess | embedder | ask-card)
      export DISPATCH_E2E_SERVER_BIN="$GITHUB_WORKSPACE/packages/envoy/dispatch-e2e"
      unset DISPATCH_E2E_PG_BIN
      flags+=(--postgresql-image "${DISPATCH_E2E_PG_IMAGE:?prepare the native PostgreSQL image}")
      if [ "$profile" = multiprocess ]; then
        export DISPATCH_E2E_ISSUER_BIN="$GITHUB_WORKSPACE/packages/envoy/dev-oidc-issuer-e2e"
        export DISPATCH_E2E_PREVIOUS_WEB_DIST="$RUNNER_TEMP/dispatch-previous/web"
        flags+=(--issuer-bin "$DISPATCH_E2E_ISSUER_BIN" --previous-web-dist "$DISPATCH_E2E_PREVIOUS_WEB_DIST")
        if [ -n "${DISPATCH_E2E_RETENTION_BUILD:-}" ]; then
          flags+=(--retention-web-dist "$DISPATCH_E2E_RETENTION_BUILD/web")
        fi
        printf 'DISPATCH_E2E_ISSUER_BIN=%s\nDISPATCH_E2E_PREVIOUS_WEB_DIST=%s\n' \
          "$DISPATCH_E2E_ISSUER_BIN" "$DISPATCH_E2E_PREVIOUS_WEB_DIST" >> "$GITHUB_ENV"
        "$writer" checkout --root "$PWD" >> "$GITHUB_ENV"
      fi
      ;;
    *) echo "unknown browser profile: $profile" >&2; exit 2 ;;
  esac
  export DISPATCH_E2E_SERVER_WEB_DIST="$GITHUB_WORKSPACE/packages/dispatch/web/dist"
  printf 'DISPATCH_E2E_SERVER_BIN=%s\nDISPATCH_E2E_SERVER_WEB_DIST=%s\n' \
    "$DISPATCH_E2E_SERVER_BIN" "$DISPATCH_E2E_SERVER_WEB_DIST" >> "$GITHUB_ENV"
  settings=$(cd packages/dispatch && bun e2e/harness-postgres.ts runtime-inputs "$profile")
  if [ "${GITHUB_ACTIONS:-}" = true ] && [ "${LEGION_HOST_INPUTS_CAPTURE:-}" = 1 ]; then
    export LEGION_HOST_INPUTS_BROWSER_SELECTION=
    if selection_dir=$(mktemp -d "$RUNNER_TEMP/host-input-browser.XXXXXXXX" 2>/dev/null); then
      export LEGION_HOST_INPUTS_BROWSER_SELECTION="$selection_dir/selection.json"
    fi
    printf 'LEGION_HOST_INPUTS_BROWSER_SELECTION=%s\n' "$LEGION_HOST_INPUTS_BROWSER_SELECTION" >> "$GITHUB_ENV"
  fi
  exec "$writer" browser "${flags[@]}" --dispatch-bin "$DISPATCH_E2E_SERVER_BIN" \
    --postgresql-settings-json "$settings"
fi

runtime_inputs=$("$writer" services \
  --images-json "$SERVICE_IMAGES_JSON" --settings-json "$SERVICE_SETTINGS_JSON")
while IFS='=' read -r name value; do export "$name=$value"; done <<<"$runtime_inputs"
if [ "${1:-}" = run ]; then
  [ "$#" -eq 4 ] || { echo 'run requires <job> <profile> <leg>' >&2; exit 2; }
  job=$2
  profile=$3
  leg=$4
  flags=(--test_env=DISPATCH_E2E_PG_CONNECTIONS --test_env=GITHUB_WORKSPACE --test_env=RUNNER_TEMP
    --test_env=LC_ALL --test_env=LANG)
  case "$profile" in
    chromium-alone | chromium-bus | firefox-alone | webkit-alone)
      unit=alone
      flags+=(--test_env=PLAYWRIGHT_BROWSERS_PATH)
      ;;
    multiprocess)
      unit=multiprocess
      flags+=(--test_env=HOME --test_env=DISPATCH_E2E_PG_IMAGE --test_env=DISPATCH_E2E_PG_STALL_DIR
        --test_env=DISPATCH_E2E_RETENTION_BUILD)
      ;;
    embedder | ask-card)
      unit=$profile
      flags+=(--test_env=HOME --test_env=DISPATCH_E2E_PG_IMAGE)
      ;;
    *) echo "unknown browser profile: $profile" >&2; exit 2 ;;
  esac
  out="$RUNNER_TEMP/bazel-test/$job-$unit-$leg"
  mkdir -p "$out"
  exec bazel test --config=ci "${flags[@]}" --nozip_undeclared_test_outputs \
    --remote_download_outputs=all --build_event_json_file="$out/bep.json" \
    "//packages/dispatch:e2e_${profile//-/_}"
fi

job=$1
shard=$2
lane=$3
out="$RUNNER_TEMP/bazel-test/$job-shard-$shard"
mkdir -p "$out"
legacy_flags=()
[ "$lane" != full ] || legacy_flags+=(--test_env=DISPATCH_E2E_LEGACY_WEB_DIST)
bazel test --config=ci \
  "${legacy_flags[@]}" --test_env=DISPATCH_E2E_PG_CONNECTIONS \
  --test_env=GITHUB_WORKSPACE --test_env=RUNNER_TEMP --test_env=PLAYWRIGHT_BROWSERS_PATH \
  --test_env=LC_ALL --test_env=LANG --nozip_undeclared_test_outputs \
  --remote_download_outputs=all --build_event_json_file="$out/bep.json" \
  "//packages/dispatch:e2e_${lane//-/_}_shard_${shard}"
