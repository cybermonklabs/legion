#!/usr/bin/env bash
# Runs either live proof over the declared checkout and prebuilt legion binary.
# A successful Go exit is not enough: it can mean no test matched or the test
# skipped. Make a fresh evidence directory and require the proof's pass file.
#
# The inner runs with the test's own environment and working directory, the runfiles root, from
# which the target's $(rootpath) arguments are found; rules_go's test main changes to the inner's
# package directory itself (GO_TEST_RUN_FROM_BAZEL, which the target sets).
#
# Usage (the target's args):
#   step-models-chain-run.sh [--late-completion] <inner> [<argument>...]
set -euo pipefail

usage='usage: step-models-chain-run.sh [--late-completion] <inner> [<argument>...]'
proof=TestStepModelsLive
output_name=step-models-evidence
if [ "${1:-}" = --late-completion ]; then
  proof=TestLateCompletionsThroughTheRealClaudeLegionToolLive
  output_name=late-completion-evidence
  shift
fi
if [ "$#" -eq 0 ]; then
  echo "$usage" >&2
  exit 2
fi
inner=$1
shift

outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR for a test}
evidence=$outputs/$output_name
mkdir -p "$outputs"
if ! mkdir "$evidence"; then
  echo "step-models-chain-run.sh: $evidence is already there, and an earlier run's passed.txt in it would pass this run, so no test ran" >&2
  exit 1
fi
unset LEGION_E2E_STEP_MODELS_EVIDENCE LEGION_E2E_LATE_COMPLETION_PASS_FILE
passed=$evidence/passed.txt
if [ "$proof" = TestStepModelsLive ]; then
  export LEGION_E2E_STEP_MODELS_EVIDENCE=$evidence
else
  export LEGION_E2E_LATE_COMPLETION_PASS_FILE=$passed
fi
export LEGION_E2E_DAEMON_LOG=$evidence/daemon.log

legion=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/${LEGION_TEST_BUILD_LEGION:?the target names the legion runfile}
if [ ! -f "$legion" ] || [ ! -x "$legion" ]; then
  echo "step-models-chain-run.sh: no executable legion runfile at $legion" >&2
  exit 2
fi
export LEGION_E2E_LEGION_BINARY=$legion
export LEGION_E2E_CHECKOUT_ROOT=${LEGION_TEST_CHECKOUT:?the source_tree tool sets LEGION_TEST_CHECKOUT}
# testbin.OMPHome extracts natives from the declared omp into this cache, then links them into
# each proof's own pane HOME.
export HOME=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR for a test}/home
export XDG_CACHE_HOME=$HOME/.cache
mkdir -p "$HOME"

status=0
"$inner" "$@" || status=$?
if [ "$status" -ne 0 ]; then
  exit "$status"
fi

if [ ! -f "$passed" ]; then
  echo "step-models-chain-run.sh: the inner passed, and $proof wrote no $passed, so the live proof did not pass: it skipped, or -test.run did not match it" >&2
  exit 1
fi
if [ ! -s "$passed" ]; then
  echo "step-models-chain-run.sh: the inner passed, and $passed is empty, so the live proof did not pass" >&2
  exit 1
fi
if [ "$proof" = TestStepModelsLive ]; then
  echo "step-models-chain-run.sh: the step-models chain passed: $(cat "$passed")"
else
  echo "step-models-chain-run.sh: $(cat "$passed")"
fi
