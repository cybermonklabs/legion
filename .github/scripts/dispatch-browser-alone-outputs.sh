#!/usr/bin/env bash
# Restore the test outputs of the alone target one leg of the nightly's alone job ran, or of the
# layout target its layout job ran, for the leg's artifact uploads.
#
#   .github/scripts/dispatch-browser-alone-outputs.sh <project> [<target>]
#
# <target> is the target's name in //packages/dispatch, e2e_<project> with `-` as `_` unless given;
# the layout job gives e2e_layout for its project chromium-layout. The target keeps what its run
# writes under its undeclared outputs
# (.github/scripts/dispatch-browser-alone-suite.sh), which the browser step leaves unzipped
# (--nozip_undeclared_test_outputs) in the target's test.outputs beside its test.log. This copies
# from there:
#   blob-report/ and rows/ to $RUNNER_TEMP/leg-report/, which the leg uploads for the merge job;
#   record/ to $RUNNER_TEMP/dispatch-e2e-record/, and test-results/ to $RUNNER_TEMP/test-results/.
# Each goes to a directory of its own, since only the first line of a multi-line upload `path:` is
# translated into the container's own filesystem. A missing blob report or row count fails the
# step by name, after the rest is copied for upload.
#
# Run from the checkout, after the browser step, with $RUNNER_TEMP set (the alone and layout jobs'
# step "Restore the leg's test outputs").
set -euo pipefail

if [ "$#" -ne 1 ] && [ "$#" -ne 2 ]; then
  echo "::error::dispatch-browser-alone-outputs.sh takes the leg's Playwright project and, where it is not e2e_<project>, its target" >&2
  exit 1
fi
project=$1
target=${2:-e2e_${project//-/_}}
outputs="$(bazel info --config=ci bazel-testlogs)/packages/dispatch/$target/test.outputs"
mkdir -p "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP/test-results"
status=0
for part in blob-report rows; do
  [ ! -d "$outputs/$part" ] || cp -R "$outputs/$part" "$RUNNER_TEMP/leg-report/"
done
[ ! -d "$outputs/record" ] || cp -R "$outputs/record/." "$RUNNER_TEMP/dispatch-e2e-record/"
[ ! -d "$outputs/test-results" ] || cp -R "$outputs/test-results/." "$RUNNER_TEMP/test-results/"
for owed in "blob-report/report-alone-$project.zip" "rows/alone-$project.txt"; do
  if [ ! -s "$RUNNER_TEMP/leg-report/$owed" ]; then
    echo "::error:://packages/dispatch:$target left no $owed in $outputs" >&2
    status=1
  fi
done
exit "$status"
