#!/usr/bin/env bash
# Writes the changes job's scope outputs before its base and Bazel selection steps run.
# Inputs from the runner: GITHUB_EVENT_NAME, GITHUB_REF and GITHUB_OUTPUT.
# Inputs from the step's env: IS_MAIN from the ref step, EVERY_JOB,
# TWO_BUILDS_PREVIOUS and FORMAL_MODELS_DEEP from the workflow's dispatch inputs.
# Each step input can be empty. Boolean inputs use the strings true and false.
# An off output is empty, not the non-empty string false.
# GitHub expressions treat a non-empty output string as true.
# The three outputs are appended together to GITHUB_OUTPUT.
# ci-router-outputs.test.sh runs this script through ci.yaml's changes job.
# Its controls edit copies of this script, not the changes job.
set -euo pipefail

[ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ -n "$TWO_BUILDS_PREVIOUS" ] && t=true || t=
if [ -n "$t" ] && [[ $IS_MAIN == true || $EVERY_JOB == true ]]; then
  echo "::error::two-builds-previous runs the two-build job alone: dispatch a tag or a branch, not main, and without every-job" >&2
  exit 1
fi
[ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ "$FORMAL_MODELS_DEEP" = true ] && d=true || d=
if [ -n "$d" ] && [[ $EVERY_JOB == true || -n $t || $GITHUB_REF != refs/heads/* ]]; then
  echo "::error::formal-models-deep runs alone: dispatch a branch without every-job or two-builds-previous" >&2
  exit 1
fi
[ -z "$t" ] && [ -z "$d" ] && [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && { [ "$IS_MAIN" = true ] || [ "$EVERY_JOB" = true ] || [[ $GITHUB_REF != refs/heads/* ]]; } && v=true || v=
[ "$GITHUB_EVENT_NAME" != schedule ] || v=true
{
  echo "every_job=$v"
  echo "two_builds_alone=$t"
  echo "formal_models_deep=$d"
} >> "$GITHUB_OUTPUT"
[ -z "$t" ] || echo "two-builds-previous names $TWO_BUILDS_PREVIOUS, so this run selects the two-build job alone"
