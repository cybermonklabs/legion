#!/usr/bin/env bash
# The scope step of ci.yaml's changes job: whether this run selects every job, and whether it runs
# the two-build job alone, written to GITHUB_OUTPUT as every_job and two_builds_alone, each `true`
# or empty (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job,
# .github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone). A
# scheduled run selects every job
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
# Its text is here rather than in ci.yaml, which check-workflow-files.sh holds to 64,000 bytes.
# Reads GITHUB_EVENT_NAME, GITHUB_REF, IS_MAIN, EVERY_JOB and TWO_BUILDS_PREVIOUS from the step's
# environment; a dispatch that names two-builds-previous on main or beside every-job is refused.
# A scheduled run selects every job
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
[ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ -n "$TWO_BUILDS_PREVIOUS" ] && t=true || t=
if [ -n "$t" ] && [[ $IS_MAIN == true || $EVERY_JOB == true ]]; then
  echo "::error::two-builds-previous runs the two-build job alone: dispatch a tag or a branch, not main, and without every-job" >&2
  exit 1
fi
[ -z "$t" ] && [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && { [ "$IS_MAIN" = true ] || [ "$EVERY_JOB" = true ] || [[ $GITHUB_REF != refs/heads/* ]]; } && v=true || v=
[ "$GITHUB_EVENT_NAME" != schedule ] || v=true
echo "every_job=$v" >> "$GITHUB_OUTPUT"
echo "two_builds_alone=$t" >> "$GITHUB_OUTPUT"
[ -z "$t" ] || echo "two-builds-previous names $TWO_BUILDS_PREVIOUS, so this run selects the two-build job alone"
