#!/usr/bin/env bash
# The runner of //packages/daemon/internal/daemon:daemon_step_models_chain_test, which
# bazel/tools/with-tools.sh runs under bazel/sh/deadline.sh: with-tools.sh resolves the target's
# declared claude tool and sets LEGION_TEST_CLAUDE first, then this runs the target's inner test,
# the package's go_test compiled with the e2e tag (go_tagged_inner, bazel/go/defs.bzl), over the
# step-models chain.
#
# TestStepModelsLive writes its evidence to the directory LEGION_E2E_STEP_MODELS_EVIDENCE names,
# and writes passed.txt there as its last act, only where it neither failed nor skipped
# (step_models_live_test.go). Bazel passes a target whose test skipped or whose -test.run matched
# no test, so this runner
# - makes the directory step-models-evidence in $TEST_UNDECLARED_OUTPUTS_DIR, which the leg keeps
#   with the target's other outputs, and exports it as LEGION_E2E_STEP_MODELS_EVIDENCE, with
#   LEGION_E2E_DAEMON_LOG naming daemon.log in it: the two variables CI's step-models-chain job
#   set, with the same meaning, before the build graph chose CI's work. Bazel empties the outputs
#   before each run, so the directory is new; where it is already there, it could hold an earlier
#   run's passed.txt, so the runner fails and runs nothing;
# - runs the inner with its arguments, and where the inner fails exits with its status and checks
#   nothing;
# - once the inner has passed, fails unless passed.txt is in that directory and is not empty.
# The inner's TestMain checks passed.txt too where the variable is set (checkStepModelsEvidence,
# main_test.go); this runner is what sets it, and its own check holds the target to the file
# whatever the binary does.
#
# The inner runs with the test's own environment and working directory, the runfiles root, from
# which the target's $(rootpath) arguments are found; rules_go's test main changes to the inner's
# package directory itself (GO_TEST_RUN_FROM_BAZEL, which the target sets).
#
# Usage (the target's args):
#   step-models-chain-run.sh <inner> [<argument>...]
set -euo pipefail

usage='usage: step-models-chain-run.sh <inner> [<argument>...]'
if [ "$#" -eq 0 ]; then
  echo "$usage" >&2
  exit 2
fi
inner=$1
shift

outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR for a test}
evidence=$outputs/step-models-evidence
mkdir -p "$outputs"
if ! mkdir "$evidence"; then
  echo "step-models-chain-run.sh: $evidence is already there, and an earlier run's passed.txt in it would pass this run, so no test ran" >&2
  exit 1
fi
export LEGION_E2E_STEP_MODELS_EVIDENCE=$evidence
export LEGION_E2E_DAEMON_LOG=$evidence/daemon.log

status=0
"$inner" "$@" || status=$?
if [ "$status" -ne 0 ]; then
  exit "$status"
fi

passed=$evidence/passed.txt
if [ ! -f "$passed" ]; then
  echo "step-models-chain-run.sh: the inner passed, and TestStepModelsLive wrote no $passed, so the step-models chain did not pass: it skipped, or -test.run did not match it" >&2
  exit 1
fi
if [ ! -s "$passed" ]; then
  echo "step-models-chain-run.sh: the inner passed, and $passed is empty, so the step-models chain did not pass" >&2
  exit 1
fi
echo "step-models-chain-run.sh: the step-models chain passed: $(cat "$passed")"
