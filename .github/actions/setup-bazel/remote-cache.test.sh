#!/usr/bin/env bash
# Exercise the reader (remote-cache.sh) with owned native fixture processes: the decision for a
# fork, a missing name and a run the reader role's trust does not admit, the real start of a
# stand-in that reads its S3 settings and credentials as bazel-remote does, the failures that must
# leave Bazel unconfigured, and the stop of only the process the start owns.
# The file-only test imports the standard library alone, so it builds outside every module
# (GOWORK=off). Under Bazel it keeps a build cache in its own TEST_TMPDIR, since the sandbox mounts
# the job's GOCACHE read-only.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [ -n "${TEST_TMPDIR:-}" ]; then
  export GOCACHE="$TEST_TMPDIR/gocache"
fi
REMOTE_CACHE_SCRIPT="$script_dir/remote-cache.sh" GOWORK=off GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v "$script_dir/testdata/remote-cache_test.go"
