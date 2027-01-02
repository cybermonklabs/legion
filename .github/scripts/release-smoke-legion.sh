#!/usr/bin/env bash
# The smoke test of the linux/amd64 `legion` and `legiond` the release build wrote: `legion version`
# names this release's version and the commit the run builds on one line, and `legiond version`
# prints the same line under its own name.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-smoke-legion.sh
#
# No arguments. It reads two variables of the step's environment: $VERSION, the version this run
# releases, and $GITHUB_SHA, which the runner sets. It runs
# out/legion-linux-amd64/legion and out/legion-linux-amd64/legiond, which release-build-legion.sh
# wrote, each named by its path from the repository root, so that is the working directory.
#
# Run from the repository root:
#   VERSION=<version> GITHUB_SHA=<commit> .github/scripts/release-smoke-legion.sh
# CI runs it in release.yaml's legion_build job, at the step "Smoke test".
set -euo pipefail

version=$(out/legion-linux-amd64/legion version)
echo "$version"
test "$version" = "legion v$VERSION commit $GITHUB_SHA"
daemon_version=$(out/legion-linux-amd64/legiond version)
echo "$daemon_version"
test "$daemon_version" = "legiond${version#legion}"
