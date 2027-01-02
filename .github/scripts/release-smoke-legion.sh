#!/usr/bin/env bash
# The smoke test of the linux/amd64 `legion` and `legiond` the release build wrote: `legion version`
# names this release's version, the commit the run builds and the plugin pair the binary links, on
# exactly two lines, and `legiond version` prints the same two lines under its own name.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-smoke-legion.sh
#
# No arguments. It reads four variables of the step's environment: $VERSION, the version this run
# releases, $PI_LEGION_VERSION and $PI_ENVOY_VERSION, the plugin pair the binary links (carried
# from plan_and_reserve's plan output), and $GITHUB_SHA, which the runner sets. It runs
# out/legion-linux-amd64/legion and out/legion-linux-amd64/legiond, which release-build-legion.sh
# wrote, each named by its path from the repository root, so that is the working directory.
#
# Run from the repository root:
#   VERSION=<version> PI_LEGION_VERSION=<version> PI_ENVOY_VERSION=<version> \
#     GITHUB_SHA=<commit> .github/scripts/release-smoke-legion.sh
# CI runs it in release.yaml's legion_build job, at the step "Smoke test".
set -euo pipefail

version=$(out/legion-linux-amd64/legion version)
echo "$version"
lines=$(printf '%s\n' "$version" | wc -l)
test "$lines" -eq 2
test "$(printf '%s\n' "$version" | sed -n '1p')" = "legion v$VERSION commit $GITHUB_SHA"
test "$(printf '%s\n' "$version" | sed -n '2p')" = "plugins @sjawhar/pi-legion $PI_LEGION_VERSION @sjawhar/pi-envoy $PI_ENVOY_VERSION"
daemon_version=$(out/legion-linux-amd64/legiond version)
echo "$daemon_version"
test "$daemon_version" = "legiond${version#legion}"
