#!/usr/bin/env bash
# Restore the test outputs of the alone or layout target one leg of the nightly's alone or layout
# job ran, for the leg's artifact uploads.
#
#   dispatch-browser-alone-outputs.sh <target>
#
# <target> is the target's name in packages/dispatch: e2e_chromium_alone, e2e_chromium_bus,
# e2e_firefox_alone, e2e_webkit_alone or e2e_layout. The target runs in Bazel's sandbox and keeps
# what its run left in its undeclared outputs (.github/scripts/dispatch-browser-alone-suite.sh),
# which the job's `bazel test --nozip_undeclared_test_outputs` leaves under bazel-testlogs after an
# executed run and a reused result alike: a cached result brings its outputs through setup-bazel's
# --remote_download_regex=.*testlogs/.* (remote-cache.sh). From there it copies:
#   blob-report/ and rows/ to $RUNNER_TEMP/leg-report/, which the merge job reads;
#   record/ to $RUNNER_TEMP/dispatch-e2e-record/;
#   test-results/, the failed rows' traces, to $RUNNER_TEMP/test-results/.
# The blob report and the row count are owed: the merge job fails a leg whose blob is missing, so a
# run that left either out fails this step by name, after everything present is copied. A run with
# no failed row leaves no traces, and none are owed.
#
# Run from the repository root, after the job's bazel test, with RUNNER_TEMP set:
#   .github/scripts/dispatch-browser-alone-outputs.sh e2e_webkit_alone
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "::error::dispatch-browser-alone-outputs.sh takes the target's name, e2e_<project>" >&2
  exit 1
fi
target=$1
case $target in
  e2e_chromium_alone | e2e_chromium_bus | e2e_firefox_alone | e2e_webkit_alone | e2e_layout) ;;
  *)
    echo "::error::dispatch-browser-alone-outputs.sh: $target is no alone or layout target of packages/dispatch" >&2
    exit 1
    ;;
esac
: "${RUNNER_TEMP:?dispatch-browser-alone-outputs.sh copies into RUNNER_TEMP, which the runner sets}"

# Clear first, so no earlier step's files stand in for this run's.
rm -rf "$RUNNER_TEMP/leg-report" "$RUNNER_TEMP/dispatch-e2e-record" "$RUNNER_TEMP/test-results"
outputs="$(bazel info --config=ci bazel-testlogs)/packages/dispatch/$target/test.outputs"
if [ ! -d "$outputs" ]; then
  echo "::error::$target left no undeclared outputs at $outputs: Bazel kept no result of it" >&2
  exit 1
fi

failed=0
mkdir -p "$RUNNER_TEMP/leg-report"
for owed in blob-report rows; do
  if [ -n "$(ls -A "$outputs/$owed" 2>/dev/null)" ]; then
    cp -R "$outputs/$owed" "$RUNNER_TEMP/leg-report/"
  else
    echo "::error::$target left no $owed/ in its outputs ($outputs), which the merge job reads" >&2
    failed=1
  fi
done
if [ -d "$outputs/record" ]; then
  cp -R "$outputs/record" "$RUNNER_TEMP/dispatch-e2e-record"
else
  echo "::warning::$target left no record/ in its outputs ($outputs)" >&2
fi
if [ -d "$outputs/test-results" ]; then
  cp -R "$outputs/test-results" "$RUNNER_TEMP/test-results"
fi
ls -lR "$RUNNER_TEMP/leg-report"
exit "$failed"
