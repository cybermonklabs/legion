#!/usr/bin/env bash
# Build the collector, bazel-cache (tools/bazelci/cmd/bazel-cache), with Bazel, and install it at
# $RUNNER_TEMP/bazel-ci-bin/bazel-cache, where collect.sh runs it.
# .github/actions/setup-bazel runs this once in each job that builds or tests on a run that keeps
# its invocation artifacts (a merge group, a push to main or a dispatch of a scratch/ branch),
# after the remote cache reader started and before any invocation of the job, so no later command
# can clean or replace what the job's invocations leave before they are collected. The build is
# an invocation of its own, run through run.sh into $RUNNER_TEMP/bazel-invocations/helper, and the
# job's first collect step collects it beside its own invocation. A build that fails fails the
# step.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
target=//tools/bazelci/cmd/bazel-cache
"$here/run.sh" "$RUNNER_TEMP/bazel-invocations/helper" build --config=ci "$target"
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
file=$(bazel cquery --config=ci --output=files "$target")
execroot=$(bazel info execution_root)
install -D -m 0755 -- "$execroot/$file" "$RUNNER_TEMP/bazel-ci-bin/bazel-cache"
echo "setup-bazel: the invocation collector $target at $RUNNER_TEMP/bazel-ci-bin/bazel-cache"
