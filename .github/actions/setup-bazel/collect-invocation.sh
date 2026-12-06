#!/usr/bin/env bash
# Collect the planner, shard driver's or report merger's own Bazel invocation after it ends.
# Group invocations are collected by bazel-shards itself, before another group replaces outputs.
# why: .github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries
set -euo pipefail

case "$RUNNER_ARCH" in
  X64) architecture=x64 ;;
  ARM64) architecture=arm64 ;;
  *) echo '::error::unsupported runner architecture' >&2; exit 1 ;;
esac
"$RUNNER_TEMP/bazel-ci-bin/bazel-cache" bundle \
  --bep "$RUNNER_TEMP/bazel-invocation/bep.json" \
  --exec-log "$RUNNER_TEMP/bazel-invocation/execution-log.binpb.zst" \
  --disk-cache "$RUNNER_TEMP/bazel-new" \
  --results "$RUNNER_TEMP/bazel-results/$CACHE_INVOCATION" \
  --cache "$RUNNER_TEMP/bazel-cache/$CACHE_INVOCATION" \
  --head-sha "$(git rev-parse HEAD)" --job "$CACHE_JOB" --invocation "$CACHE_INVOCATION" \
  --architecture "$architecture" --command run
