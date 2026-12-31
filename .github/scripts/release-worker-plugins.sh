#!/usr/bin/env bash
set -euo pipefail
resolve="$GITHUB_WORKSPACE/.github/scripts/release-resolve-version.sh"
for f in pi_envoy:pi-envoy-v:packages/pi-envoy pi_legion:pi-legion-v:packages/pi-legion pi_dispatch:pi-dispatch-v:plugins/pi-dispatch; do
  IFS=: read -r family prefix dir <<< "$f"
  v=$(jq -er --arg f "$family" '.[$f].resolved_version // empty | select(type == "string") | select(test("\\A(0|[1-9][0-9]*)([.](0|[1-9][0-9]*)){2}\\z"))' <<< "$RELEASE_PLAN" 2>/dev/null) || {
    [ "$GITHUB_EVENT_NAME" != push ] || exit 1
    v=$("$resolve" --resolved "$family" "$prefix" "$dir")
  }
  printf '%s=%s\n' "$family" "$v"
done
