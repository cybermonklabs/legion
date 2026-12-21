#!/usr/bin/env bash
# Run a Dispatch browser target's command with the run's identity, read when the test runs.
#
#   .github/scripts/dispatch-browser-run-identity.sh <command> [<argument>...]
#
# The module-timing preload (packages/dispatch/e2e/tools/module-timing-preload.cjs) labels CI
# evidence with five per-run fields, and its reader refuses CI evidence that lacks one. A Bazel
# test that inherited them (env_inherit) would hold their values in its action key, which then
# changes on every run, so no run could reuse another run's result. Instead each job's "Set up
# Bazel" step (.github/actions/setup-bazel) writes them to $RUNNER_TEMP/run-identity.env, which
# no test declares as an input. A caller whose target Bazel may reuse, one without external, names
# that file with LEGION_BROWSER_IDENTITY_FILE, which the target inherits: its value is the file's
# path, not the fields, so the key stays the same from run to run. A caller whose target carries
# external, whose result Bazel never reuses, may pass RUNNER_TEMP, the directory that holds the
# file, instead. The wrapper reads the file only when the test executes.
# A cache hit retains the identity of the run that produced its timing evidence.
#
# Only the five names below are read; every other line of the file is ignored. Without the file
# (a run outside CI) the command runs with none of them.
set -euo pipefail

identity="${LEGION_BROWSER_IDENTITY_FILE:-${RUNNER_TEMP:-}/run-identity.env}"
if [ -n "$identity" ] && [ -f "$identity" ]; then
  while IFS='=' read -r name value; do
    case $name in
      GITHUB_RUN_ID | GITHUB_RUN_ATTEMPT | GITHUB_JOB | RUNNER_NAME | GITHUB_SHA) export "$name=$value" ;;
    esac
  done < "$identity"
fi
exec "$@"
