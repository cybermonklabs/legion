#!/usr/bin/env bash
# Runs the full-tree Gazelle diff, bounded at 4 minutes, and turns its exit into an ::error that
# names the fix. Both the merge-group `lint` job and the pull-request `lint-fast` job call it
# (.github/workflows/ci-job-lint.yaml), so the bound and the repair message live in one place.
# Exits 0 when every BUILD.bazel is the one Gazelle writes, 1 otherwise (a difference or a timeout).
set -uo pipefail
timeout 4m bazel run --config=ci //:gazelle -- -mode=diff
s=$?
if [ "$s" = 0 ]; then
  exit 0
fi
if [ "$s" = 124 ]; then
  echo "::error::the Gazelle diff ran past its 4 minutes" >&2
else
  echo "::error::a BUILD.bazel is not the one Gazelle writes; run bazel run //:gazelle from the repository root and commit what it changes" >&2
fi
exit 1
