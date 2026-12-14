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
# is no input of any test, and every browser target of packages/dispatch/BUILD.bazel starts its
# command with this script, which exports them from that file when the test runs, as Bazel
# keeps its own volatile status values out of an action's key. A result the cache serves keeps
# the identity of the run that executed it, the run its timing evidence describes.
#
# Only the five names below are read; every other line of the file is ignored. Without the file
# (a run outside CI) the command runs with none of them.
set -euo pipefail

identity="${RUNNER_TEMP:-}/run-identity.env"
if [ -n "${RUNNER_TEMP:-}" ] && [ -f "$identity" ]; then
  while IFS='=' read -r name value; do
    case $name in
      GITHUB_RUN_ID | GITHUB_RUN_ATTEMPT | GITHUB_JOB | RUNNER_NAME | GITHUB_SHA) export "$name=$value" ;;
    esac
  done < "$identity"
fi
exec "$@"
