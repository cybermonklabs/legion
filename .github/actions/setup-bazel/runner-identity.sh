#!/usr/bin/env bash
# setup-bazel's runner and service input identities, in a job that uses the remote cache: exports
# LEGION_RUNNER_TOOLS, which hashes the actual runner executables, their loader-resolved
# libraries, Git helpers and templates, and named compiler support files; and
# LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS, which hold the identities of no services at
# first. The service step of .github/scripts/ci-leg.sh records running services' identities in a
# frozen runtime rc file for its ordinary and daily test invocations. Browser shards declare their
# own service identities before running. Connection addresses never identify a service, and these
# keys grant no cache eligibility.
#
# It builds //tools/bazelci/cmd/runtime-inputs once with Bazel's pinned Go SDK, after the caches
# the action restores and starts, so a job needs no host Go, and appends what its `runner` command
# prints to $GITHUB_ENV. A job that uses no remote cache skips it: it reuses no test result from
# another run, so its tests need no identity. Query-only and installation-check jobs use none.
# why: .github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence
#
# Usage (the action's identity step): bash runner-identity.sh
set -euo pipefail
# Bazel writes its client's environment into its build events.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
started=$(date +%s%N)
bazel build --config=ci //tools/bazelci/cmd/runtime-inputs
binary=$(bazel cquery --config=ci --output=files //tools/bazelci/cmd/runtime-inputs)
execution_root=$(bazel info --config=ci execution_root)
mkdir -p "$RUNNER_TEMP/legion-runtime-inputs"
cp "$execution_root/$binary" "$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs"
"$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs" runner >> "$GITHUB_ENV"
echo "setup-bazel: runtime-inputs built and run in $(( ($(date +%s%N) - started) / 1000000 )) ms"
