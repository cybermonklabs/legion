#!/usr/bin/env bash
# Preload the native judge image and publish its source-owned settings to bazel-test.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
rig="$root/packages/pi-legion/scripts/skill-scenarios/rig.sh"
bash "$rig" judge-image
inputs=$(bash "$rig" judge-inputs)
images=$(jq -ce .images <<<"$inputs")
settings=$(jq -ce .settings <<<"$inputs")
{
  printf 'images=%s\n' "$images"
  printf 'settings=%s\n' "$settings"
} >>"${GITHUB_OUTPUT:?pi-legion-runtime-inputs needs GITHUB_OUTPUT}"
