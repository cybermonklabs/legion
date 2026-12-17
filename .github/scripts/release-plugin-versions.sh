#!/usr/bin/env bash
set -euo pipefail

pair_member() {
  local released=''
  if [ "$(sed -n 's/^skip=//p' <<<"$1")" != true ]; then
    released=$(sed -n 's/^version=//p' <<<"$1")
  fi
  .github/scripts/release-push.sh pair-version "$2" "$released"
}
# The plugins' own build jobs write their "No release published" summary lines; with
# GITHUB_STEP_SUMMARY empty these two calls write none into this job's summary.
# shellcheck disable=SC2086 # $PI_ENVOY_VERSION_ARGS is the argument list, split on purpose
envoy=$(GITHUB_STEP_SUMMARY='' .github/scripts/release-push.sh version pi-envoy-v $PI_ENVOY_VERSION_ARGS)
# shellcheck disable=SC2086 # $PI_LEGION_VERSION_ARGS is the argument list, split on purpose
legion=$(GITHUB_STEP_SUMMARY='' .github/scripts/release-push.sh version pi-legion-v $PI_LEGION_VERSION_ARGS)
envoy_version=$(pair_member "$envoy" pi-envoy-v)
legion_version=$(pair_member "$legion" pi-legion-v)
if [ -z "$legion_version" ]; then
  echo "::error::Could not resolve @sjawhar/pi-legion version"
  exit 1
fi
if [ -z "$envoy_version" ]; then
  echo "::error::Could not resolve @sjawhar/pi-envoy version"
  exit 1
fi
{
  echo "pi_legion_version=$legion_version"
  echo "pi_envoy_version=$envoy_version"
} >> "$GITHUB_OUTPUT"
