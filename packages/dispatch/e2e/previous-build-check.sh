#!/usr/bin/env bash
# The check a reader of the previous release's build makes on a leg of ci.yaml before it reads that
# build: //packages/dispatch:e2e_multiprocess (e2e/multiprocess-run.sh) and
# :e2e_cross_build_previous (e2e/cross-build-run.sh previous), the targets tagged
# leg-prepare:dispatch-previous. .github/scripts/ci-targets/targets.py packs them onto one leg, and
# that leg's test step (.github/scripts/ci-leg.sh, previous_build) leaves in the first directory of
# DISPATCH_BUILD_CACHE a complete build of the release, restored or built there once before its
# Bazel run, or the record FAILED of a build that failed or that its bound cut. So a reader takes
# that copy, or fails at its start naming the release build, and never builds a copy of its own.
#
#   e2e/previous-build-check.sh
#
# Run from packages/dispatch, where DISPATCH_BUILD_CACHE is set, before
# dispatch-build-prepare.sh prepare previous, which then copies the entry. It resolves the release
# as prepare does (dispatch-build-prepare.sh resolve previous), which gives the commit the leg built
# where the run script set TWO_BUILDS_PREVIOUS to DISPATCH_LEG_PREVIOUS_COMMIT, and reads the
# record first. An empty or missing directory fails at once; any other must pass
# build-dispatch-build.sh's own test of a complete build of that commit, which the script makes on a
# non-empty directory, building nothing there. It exits 0 where the directory holds that build, and
# 1 naming what it found.
set -euo pipefail

target=${TEST_TARGET:-this reader}
fail() {
  printf 'previous-build-check: %s: %s, so it fails and builds no copy of its own\n' "$target" "$*" >&2
  exit 1
}

: "${DISPATCH_BUILD_CACHE:?e2e/previous-build-check.sh reads the build of the previous release that the leg made from the first directory of DISPATCH_BUILD_CACHE}"
dir=${DISPATCH_BUILD_CACHE%%:*}
scripts=../envoy/scripts
commit=$("$scripts/dispatch-build-prepare.sh" resolve previous) ||
  fail "it could not resolve the previous release (dispatch-build-prepare.sh resolve previous)"
if [[ -f "$dir/FAILED" ]]; then
  fail "the leg's build of the previous release ($commit) left the record $dir/FAILED: $(<"$dir/FAILED")"
fi
if [[ ! -d "$dir" || -z "$(ls -A -- "$dir")" ]]; then
  fail "the leg left no build of the previous release ($commit) in $dir"
fi
found=none
[[ ! -f "$dir/COMMIT" ]] || found=$(<"$dir/COMMIT")
if ! refusal=$("$scripts/build-dispatch-build.sh" --commit "$commit" --out "$dir" 2>&1); then
  fail "the leg's build of the previous release in $dir is no complete build of $commit (its COMMIT: $found): ${refusal//$'\n'/ }"
fi
echo "previous-build-check: $target: $dir holds the leg's complete build of the previous release, $commit"
