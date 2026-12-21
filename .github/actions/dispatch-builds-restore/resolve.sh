#!/usr/bin/env bash
# The resolve step of .github/actions/dispatch-builds-restore, which ci.yaml's test-x86_64 legs run,
# and of ci-caches.yaml's dispatch-builds fill: the commit of each earlier Dispatch build, by
# packages/envoy/scripts/dispatch-build-prepare.sh resolve, as `<build>=<commit>` lines of
# $GITHUB_OUTPUT, which each build's cache key ends in, and DISPATCH_BUILD_CACHE in $GITHUB_ENV,
# naming each build's restore directory under $RUNNER_TEMP.
#
# A refused previous or first-rollout resolve writes its line with no commit and the run goes on, so
# its restore misses and a target that reads the build refuses it itself. A refused release-1
# resolve writes no line and a notice naming the build: its pin is interim, which no CI workflow
# admits (DISPATCH_RELEASE_ONE_INTERIM), or not yet written, so no step restores or fills that build,
# the leg's other tests run, and a release-one target that runs refuses the pin itself.
set -euo pipefail

: "${GITHUB_OUTPUT:?resolve.sh writes each commit to GITHUB_OUTPUT, which the runner sets}"
: "${GITHUB_ENV:?resolve.sh writes DISPATCH_BUILD_CACHE to GITHUB_ENV, which the runner sets}"
: "${RUNNER_TEMP:?resolve.sh names each build directory under RUNNER_TEMP, which the runner sets}"
prepare=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/packages/envoy/scripts/dispatch-build-prepare.sh
readonly prepare

for build in previous first-rollout; do
  echo "$build=$("$prepare" resolve "$build")" >>"$GITHUB_OUTPUT"
done
for build in release-one-base release-one-listener release-one-daemon; do
  if commit=$("$prepare" resolve "$build"); then
    echo "$build=$commit" >>"$GITHUB_OUTPUT"
  else
    echo "::notice::dispatch-build-prepare.sh refused the $build build's pin (its refusal is above), so this job restores and fills no $build build"
  fi
done
directories=()
for build in previous first-rollout release-one-base release-one-listener release-one-daemon; do
  directories+=("$RUNNER_TEMP/dispatch-$build")
done
(
  IFS=:
  echo "DISPATCH_BUILD_CACHE=${directories[*]}"
) >>"$GITHUB_ENV"
